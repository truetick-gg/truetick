package levelnbt

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func TestHardcoreReadsRealWorlds(t *testing.T) {
	for _, tc := range []struct {
		file string
		want bool
	}{
		{"level-hardcore-off.dat", false},
		{"level-hardcore-generated-on.dat", true},
		{"level-hardcore-patched-on.dat", true},
	} {
		on, found, err := Hardcore(fixture(t, tc.file))
		if err != nil {
			t.Fatalf("%s: Hardcore: %v", tc.file, err)
		}
		if !found {
			t.Fatalf("%s: hardcore tag not found", tc.file)
		}
		if on != tc.want {
			t.Fatalf("%s: hardcore = %v, want %v", tc.file, on, tc.want)
		}
	}
}

func TestSetHardcoreRoundTrip(t *testing.T) {
	orig := fixture(t, "level-hardcore-off.dat")

	out, changed, err := SetHardcore(orig, true)
	if err != nil {
		t.Fatalf("SetHardcore(true): %v", err)
	}
	if !changed {
		t.Fatal("SetHardcore(true) on an off world reported changed=false")
	}
	on, found, err := Hardcore(out)
	if err != nil || !found || !on {
		t.Fatalf("after SetHardcore(true): on=%v found=%v err=%v", on, found, err)
	}

	// Идемпотентность: второй вызов ничего не меняет и возвращает те же байты.
	again, changed, err := SetHardcore(out, true)
	if err != nil {
		t.Fatalf("second SetHardcore(true): %v", err)
	}
	if changed {
		t.Fatal("second SetHardcore(true) reported changed=true")
	}
	if len(again) != len(out) {
		t.Fatalf("no-op call rewrote the payload: %d -> %d bytes", len(out), len(again))
	}

	// Обратно.
	back, changed, err := SetHardcore(out, false)
	if err != nil || !changed {
		t.Fatalf("SetHardcore(false): changed=%v err=%v", changed, err)
	}
	on, _, err = Hardcore(back)
	if err != nil || on {
		t.Fatalf("after SetHardcore(false): on=%v err=%v", on, err)
	}
}

// Мир, названный "hardcore", кладёт эти же байты в тело строкового тега
// LevelName. Наивный поиск подстроки нашёл бы не тот оффсет и переписал бы
// чужой байт; обход структуры обязан вернуть флаг мира.
func TestHardcoreIgnoresAWorldNamedHardcore(t *testing.T) {
	data := buildLevel(t, map[string]any{"LevelName": "hardcore", "hardcore": byte(0)})
	on, found, err := Hardcore(data)
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if on {
		t.Fatal("read the world NAME as the hardcore flag")
	}
	out, changed, err := SetHardcore(data, true)
	if err != nil || !changed {
		t.Fatalf("SetHardcore: changed=%v err=%v", changed, err)
	}
	// out is gzip-framed, so the literal bytes are not visible in it — the
	// assertion has to look at the DECOMPRESSED payload.
	zr, err := gzip.NewReader(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("patched level is not gzip: %v", err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read patched level: %v", err)
	}
	if !bytes.Contains(raw, []byte("hardcore")) {
		t.Fatal("patch destroyed the LevelName string")
	}
	on, _, _ = Hardcore(out)
	if !on {
		t.Fatal("patched world does not read back as hardcore")
	}
}

func TestHardcoreRejectsGarbage(t *testing.T) {
	if _, found, err := Hardcore([]byte("not nbt at all")); err == nil && found {
		t.Fatal("garbage parsed as a level")
	}
	trunc := fixture(t, "level-hardcore-off.dat")
	if _, _, err := Hardcore(trunc[:40]); err == nil {
		t.Fatal("truncated gzip accepted")
	}
	// Валидный NBT без тега hardcore: found=false, но не ошибка.
	data := buildLevel(t, map[string]any{"LevelName": "world"})
	on, found, err := Hardcore(data)
	if err != nil {
		t.Fatalf("valid level without the tag: %v", err)
	}
	if found || on {
		t.Fatalf("found=%v on=%v, want false/false", found, on)
	}
	if _, _, err := SetHardcore(data, true); err == nil {
		t.Fatal("SetHardcore on a level without the tag must fail loudly")
	}
}

// level.dat is customer-writable (SFTP + the file manager both reach it), so
// its bytes are attacker-chosen. A file above the cap must be rejected before
// we do anything expensive with it — proves the ceiling on the RAW/compressed
// input, independent of what decompressing it would produce.
//
// Asserts errors.Is(err, ErrLevelTooLarge) rather than merely err != nil: the
// all-zero payload here is ALSO not valid NBT (its root tag byte is 0, not
// tagCompound), so a build with the size cap removed still returns a non-nil
// error — a parse error, not a cap error — and would false-pass a weaker
// assertion. errors.Is rules that out.
func TestHardcoreRejectsOversizedInput(t *testing.T) {
	data := make([]byte, MaxLevelDatBytes+1)
	if _, _, err := Hardcore(data); !errors.Is(err, ErrLevelTooLarge) {
		t.Fatalf("want ErrLevelTooLarge for input above the size cap, got %v", err)
	}
}

// A small gzip stream can decompress to an unbounded size (a "gzip bomb").
// decode() must stop pulling bytes out of the reader once the decompressed
// size crosses the cap and return an error, rather than let io.ReadAll grow a
// buffer without bound — that is the DoS this test exists to close.
//
// Asserts errors.Is(err, ErrLevelTooLarge), not just err != nil: the
// decompressed payload here is 64 MiB of zeros, which is ALSO invalid NBT (root
// tag byte 0, not tagCompound). Without the LimitReader, decode() would happily
// decompress the whole thing and hand it to the parser, which would then fail
// with an unrelated "root tag is 0, want compound" error — non-nil, so a bare
// "err == nil" check would pass against unfixed code too. errors.Is is what
// actually proves the cap fired.
func TestDecodeRejectsGzipBomb(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	chunk := make([]byte, 1<<20) // 1 MiB of zeros, reused — compresses to ~nothing.
	// MaxLevelDatBytes is presently 16 MiB; 64 MiB decompressed is comfortably
	// past any cap this constant could reasonably hold.
	for i := 0; i < 64; i++ {
		if _, err := zw.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("64 MiB of zeros compressed to %d bytes", gz.Len())

	if _, _, err := Hardcore(gz.Bytes()); !errors.Is(err, ErrLevelTooLarge) {
		t.Fatalf("want ErrLevelTooLarge when the decompressed payload exceeds the cap, got %v", err)
	}
}

// Не-gzip payload — тоже валидный level.dat: часть инструментов пишет NBT без
// обёртки, и контракт пакета обещает его поддержку. Значит проверяем её на
// настоящих данных, а не только на мусоре.
func TestHardcoreHandlesRawUncompressedLevel(t *testing.T) {
	zr, err := gzip.NewReader(bytes.NewReader(fixture(t, "level-hardcore-off.dat")))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}

	on, found, err := Hardcore(raw)
	if err != nil || !found || on {
		t.Fatalf("raw level: on=%v found=%v err=%v", on, found, err)
	}

	out, changed, err := SetHardcore(raw, true)
	if err != nil || !changed {
		t.Fatalf("SetHardcore on raw level: changed=%v err=%v", changed, err)
	}
	// Кадр не должен появиться из ниоткуда: raw на входе — raw на выходе.
	if len(out) >= 2 && out[0] == 0x1F && out[1] == 0x8B {
		t.Fatal("raw input came back gzip-framed")
	}
	on, found, err = Hardcore(out)
	if err != nil || !found || !on {
		t.Fatalf("patched raw level: on=%v found=%v err=%v", on, found, err)
	}
}

// buildLevel writes a minimal gzipped level.dat: root compound -> "Data"
// compound -> the given fields. Supported values: string, byte.
func buildLevel(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	var inner bytes.Buffer
	writeName := func(b *bytes.Buffer, s string) {
		binary.Write(b, binary.BigEndian, uint16(len(s)))
		b.WriteString(s)
	}
	for k, v := range fields {
		switch val := v.(type) {
		case string:
			inner.WriteByte(8) // TAG_String
			writeName(&inner, k)
			writeName(&inner, val)
		case byte:
			inner.WriteByte(1) // TAG_Byte
			writeName(&inner, k)
			inner.WriteByte(val)
		default:
			t.Fatalf("buildLevel: unsupported value for %q", k)
		}
	}
	inner.WriteByte(0) // TAG_End of Data

	var root bytes.Buffer
	root.WriteByte(10) // TAG_Compound (root)
	writeName(&root, "")
	root.WriteByte(10) // TAG_Compound "Data"
	writeName(&root, "Data")
	root.Write(inner.Bytes())
	root.WriteByte(0) // TAG_End of root

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(root.Bytes())
	zw.Close()
	return gz.Bytes()
}
