package api

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"mchost/internal/provision"
)

// validServerTypes живёт в этом пакете и не экспортирован, а предикат пресета —
// в internal/provision. Ни одна сторона не видит другую целиком, поэтому новый
// тип, добавленный в API, мог бы молча получить или не получить пресет. Этот
// тест — шов: он перебирает ИСТОЧНИК ИСТИНЫ по типам и требует, чтобы для
// каждого было записано осознанное решение.
//
// Добавил тип в validServerTypes — допиши строку сюда. Это и есть смысл теста.
func TestEveryValidServerTypeHasAPresetDecision(t *testing.T) {
	want := map[string]string{
		"PAPER":    provision.PresetV2,
		"PURPUR":   provision.PresetV2,
		"VANILLA":  provision.PresetV2,
		"FORGE":    provision.PresetV2,
		"NEOFORGE": provision.PresetV2,
		"FABRIC":   provision.PresetV2,
		"PUMPKIN":  "", // Rust-ядро: JVM-флагов не существует
		"VELOCITY": "", // прокси: своего мира нет
	}
	for typ := range validServerTypes {
		expected, ok := want[typ]
		if !ok {
			t.Errorf("тип %q валиден в API, но решения по пресету для него нет — допиши строку в want", typ)
			continue
		}
		if got := provision.PresetForNewServer(typ); got != expected {
			t.Errorf("PresetForNewServer(%q) = %q, want %q", typ, got, expected)
		}
	}
	for typ := range want {
		if !validServerTypes[typ] {
			t.Errorf("want содержит %q, которого больше нет в validServerTypes — таблица протухла", typ)
		}
	}
}

// Третья копия списка JVM-ядер — в SQL миграции-бэкфилла, и разойтись ей проще
// всего: Go-тесты её не компилируют. Тест читает файл миграции и требует, чтобы
// множество типов в IN (...) совпадало с тем, что предикат считает JVM-ядром.
func TestBackfillMigrationMatchesJVMCore(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "store", "migrations", "0063_backfill_perf_preset_jvm.sql"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)upper\(type\) IN \((.*?)\)`).FindSubmatch(b)
	if m == nil {
		t.Fatal("не нашёл список типов в миграции — изменилась форма запроса, почини тест вместе с ней")
	}
	inSQL := map[string]bool{}
	for _, tok := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(string(m[1]), -1) {
		inSQL[tok[1]] = true
	}
	if len(inSQL) == 0 {
		t.Fatal("список типов в миграции пуст — тест бы зеленел на чём угодно")
	}
	for typ := range validServerTypes {
		wantIn := provision.PresetForNewServer(typ) != ""
		if inSQL[typ] != wantIn {
			t.Errorf("тип %q: в миграции %v, а jvmCore говорит %v", typ, inSQL[typ], wantIn)
		}
	}
	if !inSQL[""] {
		t.Error("пустой тип (= Paper даунстрим) должен попадать в бэкфилл")
	}
}
