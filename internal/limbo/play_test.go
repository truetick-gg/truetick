package limbo

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"

	"mchost/internal/limbo/gen"
	"mchost/internal/limbo/nbt"
	"mchost/internal/protocol"
	"mchost/internal/proxy"
)

// TestJoinPlaySendsExpectedSequence drives joinPlay() against a scripted
// client and pins the contract task-E4-brief.md grades on: the exact
// packet-id order, PlayLogin's dimension-type index at its documented
// offset, GameEvent's exact reason+value bytes, and BossBar's NBT title
// bytes. The remaining bodies (ChunkCenter/ChunkData/SyncPos/Title/Subtitle)
// are cross-checked against their own pure builder functions called with the
// same arguments joinPlay is documented to use, so a regression in either
// the sequence or a builder surfaces here.
func TestJoinPlaySendsExpectedSequence(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	const proto = 769
	s := newTestSession(server, proto)
	s.hs.ServerAddress = "elmsmp.truetick.gg"
	s.t = proxy.Target{ID: "srv-abc123"}

	done := make(chan error, 1)
	go func() { done <- s.joinPlay() }()

	wantIDs := []int{
		s.ids.PlayLogin, s.ids.PlayGameEvent, s.ids.PlayChunkCenter, s.ids.PlayChunkData,
		s.ids.PlaySyncPos, s.ids.PlayTitle, s.ids.PlaySubtitle, s.ids.PlayBossBar,
	}
	bodies := make([][]byte, len(wantIDs))
	for i, want := range wantIDs {
		id, body := readPacket(t, client)
		if id != want {
			t.Fatalf("packet %d: id=%#x, want %#x", i, id, want)
		}
		bodies[i] = body
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("joinPlay: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("joinPlay hung after sending all 8 packets")
	}

	// --- PlayLogin: parse forward to the dimension-type index ---
	r := bytes.NewReader(bodies[0])
	var entityID int32
	if err := binary.Read(r, binary.BigEndian, &entityID); err != nil || entityID != 1 {
		t.Fatalf("PlayLogin entityId = %d, err=%v, want 1", entityID, err)
	}
	hardcore, err := r.ReadByte()
	if err != nil || hardcore != 0 {
		t.Fatalf("PlayLogin isHardcore = %d, err=%v, want 0", hardcore, err)
	}
	dimCount, _, err := protocol.ReadVarInt(r)
	if err != nil || dimCount != 1 {
		t.Fatalf("PlayLogin worldNames count = %d, err=%v, want 1", dimCount, err)
	}
	dimName, err := protocol.ReadString(r)
	if err != nil || dimName != "minecraft:the_end" {
		t.Fatalf("PlayLogin worldNames[0] = %q, err=%v, want minecraft:the_end", dimName, err)
	}
	for _, field := range []string{"maxPlayers", "viewDistance", "simulationDistance"} {
		if _, _, err := protocol.ReadVarInt(r); err != nil {
			t.Fatalf("PlayLogin %s: %v", field, err)
		}
	}
	for _, field := range []string{"reducedDebugInfo", "enableRespawnScreen", "doLimitedCrafting"} {
		if _, err := r.ReadByte(); err != nil {
			t.Fatalf("PlayLogin %s: %v", field, err)
		}
	}
	dimTypeIdx, _, err := protocol.ReadVarInt(r) // worldState.dimension
	if err != nil {
		t.Fatalf("PlayLogin worldState.dimension: %v", err)
	}
	if want := gen.DimTypeIndex(proto); dimTypeIdx != want {
		t.Fatalf("PlayLogin worldState.dimension = %d, want gen.DimTypeIndex(%d) = %d", dimTypeIdx, proto, want)
	}

	// --- GameEvent: exact bytes (reason 13, unused float value zeroed) ---
	if !bytes.Equal(bodies[1], []byte{13, 0, 0, 0, 0}) {
		t.Fatalf("GameEvent body = % x, want [13 00 00 00 00]", bodies[1])
	}

	// --- ChunkCenter / ChunkData / SyncPos / Title / Subtitle: cross-check
	// against the pure builders joinPlay is documented to call. ---
	if !bytes.Equal(bodies[2], chunkCenterBody()) {
		t.Fatalf("ChunkCenter body mismatch: got % x", bodies[2])
	}
	if !bytes.Equal(bodies[3], emptyChunkBody(proto)) {
		t.Fatalf("ChunkData body mismatch (len=%d)", len(bodies[3]))
	}
	if !bytes.Equal(bodies[4], syncPositionBody(proto)) {
		t.Fatalf("SyncPos body mismatch: got % x", bodies[4])
	}
	if want := titleBody("elmsmp.truetick.gg is waking up"); !bytes.Equal(bodies[5], want) {
		t.Fatalf("Title body mismatch: got % x, want % x", bodies[5], want)
	}
	if want := titleBody("you'll be moved automatically · truetick.gg"); !bytes.Equal(bodies[6], want) {
		t.Fatalf("Subtitle body mismatch: got % x, want % x", bodies[6], want)
	}

	// --- BossBar: carries the NBT title bytes and matches the pure builder ---
	if !bytes.Contains(bodies[7], nbt.Text(bossBarTitle)) {
		t.Fatalf("BossBar body does not contain nbt.Text(%q)", bossBarTitle)
	}
	if want := bossBarAdd(bossBarUUID("srv-abc123"), bossBarTitle); !bytes.Equal(bodies[7], want) {
		t.Fatalf("BossBar body mismatch: got % x, want % x", bodies[7], want)
	}
}

// TestPlayLoginBodySeaLevelBranch pins the 768 version boundary: SpawnInfo
// gained a trailing seaLevel VarInt starting at protocol 768 (pc/1.21.3),
// confirmed absent at 766/767 and present at 768/769 by diffing
// limbogen-cache/protocol-*.json directly (see play.go's playLoginBody doc).
func TestPlayLoginBodySeaLevelBranch(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	body766 := newTestSession(server, 766).playLoginBody()
	body767 := newTestSession(server, 767).playLoginBody()
	body768 := newTestSession(server, 768).playLoginBody()
	body769 := newTestSession(server, 769).playLoginBody()

	if len(body767) != len(body766) {
		t.Fatalf("proto 767 must not carry seaLevel: len=%d, proto 766 len=%d", len(body767), len(body766))
	}
	if len(body769) != len(body768) {
		t.Fatalf("proto 769 must carry seaLevel just like 768: len=%d vs %d", len(body769), len(body768))
	}
	if len(body768) != len(body766)+1 {
		t.Fatalf("proto 768 body should be exactly 1 byte longer than 766 (sea level VarInt(0)): %d vs %d", len(body768), len(body766))
	}
}

// TestEmptyChunkSectionDataPaletteBranch pins the 770 version boundary for
// the per-section paletted-container byte count: pre-1.21.5 single-value
// containers carry a trailing Data Array Length byte that 1.21.5+ dropped
// (PrismarineJS/prismarine-chunk PaletteContainer.js — see play.go's
// writeSingleValuePalette doc), so each section shrinks from 8 to 6 bytes
// (2 count + 2x3 vs 2 count + 2x2).
func TestEmptyChunkSectionDataPaletteBranch(t *testing.T) {
	pre770 := emptyChunkSectionData(769)
	post770 := emptyChunkSectionData(770)

	if want := limboSectionCount * 8; len(pre770) != want {
		t.Fatalf("proto 769 section data len = %d, want %d", len(pre770), want)
	}
	if want := limboSectionCount * 6; len(post770) != want {
		t.Fatalf("proto 770 section data len = %d, want %d", len(post770), want)
	}
}

// TestEmptyChunkSectionDataFluidCountBranch pins the 775 (26.1) section layout:
// LevelChunkSection.read in the 26.1 server jar (sha1 97ccd4c0…, class
// net.minecraft.world.level.chunk.LevelChunkSection) reads a second short, the
// fluid count, right after the non-empty block count. Without it a 26.x client
// runs out of section buffer at section 12 of 16 (96 bytes where 128 are
// needed) — exactly what Mojang's own codec reported for the pre-fix bytes.
func TestEmptyChunkSectionDataFluidCountBranch(t *testing.T) {
	pre775 := emptyChunkSectionData(774)
	post775 := emptyChunkSectionData(775)

	if want := limboSectionCount * 6; len(pre775) != want {
		t.Fatalf("proto 774 section data len = %d, want %d (2 count + 2x2 containers)", len(pre775), want)
	}
	// block count i16, fluid count i16, then the two single-value containers.
	wantSection := []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
	if want := limboSectionCount * len(wantSection); len(post775) != want {
		t.Fatalf("proto 775 section data len = %d, want %d (2 block count + 2 fluid count + 2x2 containers)", len(post775), want)
	}
	for i := 0; i < limboSectionCount; i++ {
		if got := post775[i*8 : i*8+8]; !bytes.Equal(got, wantSection) {
			t.Fatalf("proto 775 section %d = % x, want % x", i, got, wantSection)
		}
	}
	for _, proto := range []int{776, 777} {
		if !bytes.Equal(emptyChunkSectionData(proto), post775) {
			t.Fatalf("proto %d must use the 775 section layout", proto)
		}
	}
}

// TestPlayLoginBodyOnlineModeBranch pins the 776 (26.2) Login change:
// ClientboundLoginPacket gained an onlineMode boolean between the spawn info
// and enforcesSecureChat (26.2 server jar sha1 823e2250…). The limbo never
// authenticates, so it is false — what a real offline-mode server sends
// (PlayerList passes server.usesAuthentication()), and it keeps the client from
// preparing chat-signing keys for a lobby with no chat.
func TestPlayLoginBodyOnlineModeBranch(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	body775 := newTestSession(server, 775).playLoginBody()
	body776 := newTestSession(server, 776).playLoginBody()

	if len(body776) != len(body775)+1 {
		t.Fatalf("proto 776 login must be exactly 1 byte (onlineMode) longer than 775: %d vs %d", len(body776), len(body775))
	}
	if got := body776[len(body776)-2:]; !bytes.Equal(got, []byte{0x00, 0x00}) {
		t.Fatalf("proto 776 login tail = % x, want onlineMode=false, enforcesSecureChat=false", got)
	}
}

// spawnInfoPreviousGameType parses a PlayLogin body forward to the byte
// holding the previous game type (see playLoginBody's field order).
func spawnInfoPreviousGameType(t *testing.T, body []byte) byte {
	t.Helper()
	r := bytes.NewReader(body)
	skip := func(n int) {
		if _, err := r.Seek(int64(n), 1); err != nil {
			t.Fatal(err)
		}
	}
	varint := func() {
		if _, _, err := protocol.ReadVarInt(r); err != nil {
			t.Fatal(err)
		}
	}
	str := func() {
		if _, err := protocol.ReadString(r); err != nil {
			t.Fatal(err)
		}
	}
	skip(4 + 1) // entity id, hardcore
	varint()    // world count (1)
	str()       // world name
	varint()    // max players
	varint()    // view distance
	varint()    // simulation distance
	skip(3)     // reduced debug info, respawn screen, limited crafting
	varint()    // dimension type
	str()       // dimension name
	skip(8)     // hashed seed
	if gm, err := r.ReadByte(); err != nil || gm != 3 {
		t.Fatalf("game type = %d, err=%v, want 3 (spectator)", gm, err)
	}
	prev, err := r.ReadByte()
	if err != nil {
		t.Fatal(err)
	}
	return prev
}

// TestPlayLoginBodyPreviousGameTypeBranch pins the 777 (26.3) spawn-info
// change: previousGameType went from a signed byte (-1 = none, 0xFF) to
// GameType.OPTIONAL_STREAM_CODEC — ByteBufCodecs.OPTIONAL_VAR_INT, where none
// is VarInt 0 (26.3 server jar sha1 33680f5f…,
// net.minecraft.network.protocol.game.CommonPlayerSpawnInfo). A 26.3 client
// reading 0xFF would take it as the first byte of a longer VarInt and misread
// every field after it.
func TestPlayLoginBodyPreviousGameTypeBranch(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	if got := spawnInfoPreviousGameType(t, newTestSession(server, 776).playLoginBody()); got != 0xFF {
		t.Fatalf("proto 776 previous game type = %#x, want 0xff (byte -1 = none)", got)
	}
	if got := spawnInfoPreviousGameType(t, newTestSession(server, 777).playLoginBody()); got != 0x00 {
		t.Fatalf("proto 777 previous game type = %#x, want 0x00 (OPTIONAL_VAR_INT none)", got)
	}
}

// TestEmptyChunkBodyHeightmapBranch pins the 770 heightmaps encoding change:
// an empty NBT compound (0x0A 0x00) below 770, a bare VarInt(0) empty list
// at 770+ (limbogen-cache/protocol-1.21.5.json's packet_map_chunk.heightmaps
// — see play.go's emptyChunkBody doc).
func TestEmptyChunkBodyHeightmapBranch(t *testing.T) {
	body769 := emptyChunkBody(769)
	body770 := emptyChunkBody(770)

	if got := body769[8:10]; !bytes.Equal(got, []byte{0x0A, 0x00}) {
		t.Fatalf("proto <770 heightmaps = % x, want empty NBT compound 0a 00", got)
	}
	if got := body770[8]; got != 0x00 {
		t.Fatalf("proto >=770 heightmaps first byte = %#x, want VarInt(0) empty list", got)
	}
}

// TestSyncPositionBodyLayoutBranch pins the 768 Sync Position layout change:
// teleport id moves from last to first, flags widens from a u8 to a u32,
// and dx/dy/dz deltas are added (limbogen-cache/protocol-1.21.1.json vs
// protocol-1.21.3.json's packet_position — see play.go's syncPositionBody
// doc).
func TestSyncPositionBodyLayoutBranch(t *testing.T) {
	pre768 := syncPositionBody(767)
	post768 := syncPositionBody(768)

	wantPre := 8*3 + 4*2 + 1 + 1 // x,y,z f64 + yaw,pitch f32 + flags u8 + teleportId VarInt(1)
	if len(pre768) != wantPre {
		t.Fatalf("proto 767 sync-pos body len = %d, want %d", len(pre768), wantPre)
	}
	wantPost := 1 + 8*6 + 4*2 + 4 // teleportId VarInt(1) + x,y,z,dx,dy,dz f64 + yaw,pitch f32 + flags u32
	if len(post768) != wantPost {
		t.Fatalf("proto 768 sync-pos body len = %d, want %d", len(post768), wantPost)
	}
	if got := pre768[len(pre768)-1]; got != 0x01 {
		t.Fatalf("proto 767 trailing teleport id byte = %#x, want 0x01 (teleport id is last pre-768)", got)
	}
	if got := post768[0]; got != 0x01 {
		t.Fatalf("proto 768 leading teleport id byte = %#x, want 0x01 (teleport id is first at 768+)", got)
	}
}

// TestBossBarAddAndUpdate pins the boss-bar builders' action ids and payload
// shape (GeyserMC/MCProtocolLib's BossBarAction enum — see play.go's
// bossBarUpdate doc): 0=Add carries the full field set, 2=UpdateHealth
// carries only health, 3=UpdateTitle carries only the NBT title.
func TestBossBarAddAndUpdate(t *testing.T) {
	uuid := bossBarUUID("server-1")

	add := bossBarAdd(uuid, "hello")
	if !bytes.Equal(add[:16], uuid[:]) {
		t.Fatal("bossBarAdd must lead with the entity uuid")
	}
	if add[16] != 0 {
		t.Fatalf("bossBarAdd action byte = %d, want 0 (Add)", add[16])
	}
	if !bytes.Contains(add, nbt.Text("hello")) {
		t.Fatal("bossBarAdd must carry the NBT title")
	}

	health := bossBarUpdate(uuid, 2, 0.5, "")
	if health[16] != 2 {
		t.Fatalf("bossBarUpdate(health) action byte = %d, want 2 (UpdateHealth)", health[16])
	}
	if want := 16 + 1 + 4; len(health) != want {
		t.Fatalf("bossBarUpdate(health) body len = %d, want %d (uuid+action+f32)", len(health), want)
	}

	title := bossBarUpdate(uuid, 3, 0, "new title")
	if title[16] != 3 {
		t.Fatalf("bossBarUpdate(title) action byte = %d, want 3 (UpdateTitle)", title[16])
	}
	if !bytes.Contains(title, nbt.Text("new title")) {
		t.Fatal("bossBarUpdate(title) must carry the NBT title")
	}
}
