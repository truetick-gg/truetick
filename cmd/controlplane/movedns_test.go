package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"mchost/internal/clouddns"
	"mchost/internal/store"
)

// fakeNodeIPs is the store.GetNode leg of the move-DNS binding: node id -> the
// nodes.public_ip column, verbatim. An empty string is the REAL production
// shape for na-1 (covered by the apex wildcard), not a missing test fixture.
type fakeNodeIPs struct {
	ips map[string]string
	err error
}

func (f fakeNodeIPs) GetNode(_ context.Context, id string) (store.Node, error) {
	if f.err != nil {
		return store.Node{}, f.err
	}
	ip, ok := f.ips[id]
	if !ok {
		return store.Node{}, errors.New("no such node")
	}
	return store.Node{ID: id, PublicIP: ip}, nil
}

// prodShapeNodes mirrors production on 2026-07-30: na-1 is the control box,
// covered by the apex wildcard `*.truetick.gg` and carrying NO public_ip;
// na-2 is an agent node with an explicit IP. Verified live, read-only:
// an unclaimed name under the apex resolves to the NA box, while a server on
// na-2 (elmsmp) resolves to na-2's own IP.
func prodShapeNodes() fakeNodeIPs {
	return fakeNodeIPs{ips: map[string]string{
		"na-1": "",
		"na-2": "198.51.100.20",
	}}
}

// Направление, которое поймал живой смок: переезд С вайлдкард-ноды НА ноду с
// собственным IP. Явная A-запись обязана появиться — иначе игрок продолжает
// приходить на старый бокс, чей edge уже не может разбудить сервер.
func TestMoveDNSRepointCreatesRecordOnANodeWithAPublicIP(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	repoint := newMoveDNSRepointer(dns, prodShapeNodes(), fakeServerLookup{}, "truetick.gg", true, func(string, ...any) {})

	if err := repoint(context.Background(), "a11", "na-2"); err != nil {
		t.Fatalf("repoint a11 -> na-2: %v", err)
	}
	if got := dns.Records["a11.truetick.gg"]; got != "198.51.100.20" {
		t.Fatalf("a11.truetick.gg must resolve to na-2 after the move, got %q", got)
	}
	if got := dns.Comments["a11.truetick.gg"]; got != clouddns.MarkerFor("truetick.gg") {
		t.Fatalf("the record must carry our ownership marker so ReconcileDNS keeps managing it, got %q", got)
	}
}

// Обратное направление — ловушка, которую смок не проходил: переезд НА ноду
// без public_ip (na-1 в проде). Старая явная запись обязана быть УДАЛЕНА, чтобы
// имя снова ловил апекс-вайлдкард. Оставить её нельзя: ReconcileDNS такой
// сервер пропускает (`ip == ""` → continue) и при этом уже пометил имя живым,
// поэтому и orphan-свип его не тронет — запись останется неверной навсегда.
func TestMoveDNSRepointRemovesRecordOnAWildcardCoveredNode(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	// The server currently lives on na-2 and has the explicit record to prove it.
	if err := dns.UpsertA(context.Background(), "a11.truetick.gg", "198.51.100.20"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	repoint := newMoveDNSRepointer(dns, prodShapeNodes(), fakeServerLookup{}, "truetick.gg", true, func(string, ...any) {})

	if err := repoint(context.Background(), "a11", "na-1"); err != nil {
		t.Fatalf("repoint a11 -> na-1: %v", err)
	}
	if ip, still := dns.Records["a11.truetick.gg"]; still {
		t.Fatalf("the explicit record must be REMOVED when the target node has no public_ip — it still points at %q, which is the node the server just left, and no reconcile pass will ever fix or sweep it", ip)
	}
	if len(dns.Deletes) != 1 || dns.Deletes[0] != "a11.truetick.gg" {
		t.Fatalf("exactly the server's own record must be deleted, got %v", dns.Deletes)
	}
	// The wildcard is not ours to touch: it carries no marker of ours, and
	// DeleteA only ever removes the exact name it was given.
	if slices.Contains(dns.Deletes, "*.truetick.gg") {
		t.Fatal("the apex wildcard must never be deleted")
	}
}

// Ошибка Cloudflare обязана дойти до пайплайна: он остановит переезд ДО сноса
// источника, а не отчитается об успехе с неверной записью.
func TestMoveDNSRepointSurfacesDNSFailures(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	// Seeded before FailAll so the delete direction has a record OF OURS to
	// find — otherwise it short-circuits on "there is nothing to remove".
	if err := dns.UpsertA(context.Background(), "a11.truetick.gg", "198.51.100.20"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	dns.FailAll = true
	repoint := newMoveDNSRepointer(dns, prodShapeNodes(), fakeServerLookup{}, "truetick.gg", true, func(string, ...any) {})

	if err := repoint(context.Background(), "a11", "na-2"); err == nil {
		t.Fatal("a failed upsert must be reported, not swallowed")
	}
	if err := repoint(context.Background(), "a11", "na-1"); err == nil {
		t.Fatal("a failed delete must be reported too — this is the direction with no reconcile safety net")
	}
}

// Удаление — первая безусловная снос-операция над записью в зоне во всём коде,
// и маркер владения (`clouddns.MarkerFor`) её не защищает: `findByName`
// намеренно отбрасывает `Comment`, поэтому `DeleteA` снесёт ЛЮБУЮ A-запись с
// этим именем. Границу владения, которую `ReconcileDNS` держит на свипе,
// обязан держать и этот вызов — сам, до удаления.
func TestMoveDNSRepointRefusesToDeleteARecordItDoesNotOwn(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	// A record with this name that we did NOT write: another control-plane on
	// the same zone (dev.truetick.gg), or a hand-made ops record.
	dns.Records["a11.truetick.gg"] = "203.0.113.7"
	dns.Comments["a11.truetick.gg"] = "somebody-elses-marker"
	repoint := newMoveDNSRepointer(dns, prodShapeNodes(), fakeServerLookup{}, "truetick.gg", true, func(string, ...any) {})

	err := repoint(context.Background(), "a11", "na-1")
	if err == nil {
		t.Fatal("deleting a record this control-plane does not own must fail loudly, not proceed")
	}
	if !strings.Contains(err.Error(), "somebody-elses-marker") {
		t.Fatalf("the error must quote the comment found so an operator can identify the owner, got %v", err)
	}
	if len(dns.Deletes) != 0 {
		t.Fatalf("nothing may be deleted, got %v", dns.Deletes)
	}
	if dns.Records["a11.truetick.gg"] != "203.0.113.7" {
		t.Fatal("the foreign record must be left exactly as it was")
	}
}

// Записи нет вовсе (сервер создавался, когда его нода уже была под вайлдкардом)
// — удалять нечего, и это успех, а не ошибка.
func TestMoveDNSRepointToleratesAMissingRecord(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	repoint := newMoveDNSRepointer(dns, prodShapeNodes(), fakeServerLookup{}, "truetick.gg", true, func(string, ...any) {})

	if err := repoint(context.Background(), "a11", "na-1"); err != nil {
		t.Fatalf("a missing record is nothing to fix: %v", err)
	}
	if len(dns.Deletes) != 0 {
		t.Fatalf("no delete call should have been issued, got %v", dns.Deletes)
	}
}

// Не прочитали ноду — не знаем, куда указывать: молчаливый успех здесь оставил
// бы клиента на адресе старой ноды.
func TestMoveDNSRepointFailsWhenTheNodeCannotBeRead(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	repoint := newMoveDNSRepointer(dns, fakeNodeIPs{err: errors.New("db down")}, fakeServerLookup{}, "truetick.gg", true, func(string, ...any) {})

	if err := repoint(context.Background(), "a11", "na-2"); err == nil {
		t.Fatal("an unreadable target node must fail the repoint")
	}
}

// Фича выключена (нет domain / кредов Cloudflare) — записями не владеет никто,
// и трогать зону нельзя вообще, ни в одну сторону.
func TestMoveDNSRepointIsInertWhenRegionlessIsOff(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	if err := dns.UpsertA(context.Background(), "a11.truetick.gg", "198.51.100.20"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	repoint := newMoveDNSRepointer(dns, prodShapeNodes(), fakeServerLookup{}, "truetick.gg", false, func(string, ...any) {})

	if err := repoint(context.Background(), "a11", "na-1"); err != nil {
		t.Fatalf("an inert repoint must succeed: %v", err)
	}
	if len(dns.Deletes) != 0 {
		t.Fatalf("nothing may be deleted while region-less addressing is off, got %v", dns.Deletes)
	}
	if dns.Records["a11.truetick.gg"] != "198.51.100.20" {
		t.Fatal("the seeded record must be left exactly as it was")
	}
}

// Зарезервированные метки ReconcileDNS пропускает; переезд обязан пропускать
// их так же, иначе запись системного сабдомена уедет на игровую ноду (и
// следующий orphan-свип её же снесёт).
func TestMoveDNSRepointSkipsReservedLabels(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	repoint := newMoveDNSRepointer(dns, prodShapeNodes(), fakeServerLookup{}, "truetick.gg", true, func(string, ...any) {})

	if err := repoint(context.Background(), "api", "na-2"); err != nil {
		t.Fatalf("a reserved label must be skipped, not failed: %v", err)
	}
	if len(dns.Upserts) != 0 || len(dns.Deletes) != 0 {
		t.Fatalf("a reserved label must not touch the zone, got upserts=%v deletes=%v", dns.Upserts, dns.Deletes)
	}
}

// fakeServerLookup is the store.GetServer leg of the move-DNS binding: it
// hands back a fixed store.Server (and optionally an error) regardless of the
// id asked for, which is enough for these tests — none of them exercise more
// than one server per repoint call.
type fakeServerLookup struct {
	srv store.Server
	err error
}

func (f fakeServerLookup) GetServer(context.Context, string) (store.Server, error) {
	return f.srv, f.err
}

// A server with legacy aliases moving onto a node WITH a public_ip must have
// every alias re-pointed at the new node, not just the primary name — and the
// pin comment must not be the sweep marker, or ReconcileDNS's orphan sweep
// would delete it the next time it runs (its live set holds primary
// hostnames only).
func TestRepointPinsEveryLegacyAlias(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	nodes := fakeNodeIPs{ips: map[string]string{"eu-1": "203.0.113.10"}}
	servers := fakeServerLookup{srv: store.Server{
		ID:              "larchsmp2",
		HostnameAliases: []string{"larchsmp2.eu2.truetick.gg"},
	}}
	repoint := newMoveDNSRepointer(dns, nodes, servers, "truetick.gg", true, func(string, ...any) {})

	if err := repoint(context.Background(), "larchsmp2", "eu-1"); err != nil {
		t.Fatalf("repoint: %v", err)
	}
	if got := dns.Records["larchsmp2.truetick.gg"]; got != "203.0.113.10" {
		t.Fatalf("primary = %q, want the new node IP", got)
	}
	if got := dns.Records["larchsmp2.eu2.truetick.gg"]; got != "203.0.113.10" {
		t.Fatalf("alias = %q, want the new node IP", got)
	}
	if got := dns.Comments["larchsmp2.eu2.truetick.gg"]; got == dns.Marker() {
		t.Fatalf("alias pin carries the sweep marker %q — the orphan sweep would delete it", got)
	}
}

// A move onto a node with NO public_ip (the wildcard-covered control box)
// cannot repoint an alias: an alias has no wildcard of its own to fall back
// to (that belongs to the node the server just LEFT), so leaving or deleting
// the pin both resolve to a wrong answer. The step must fail loudly and name
// the stranded aliases rather than silently skip or delete them.
func TestRepointRefusesWhenTargetHasNoIPAndServerHasAliases(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	nodes := fakeNodeIPs{ips: map[string]string{"na-1": ""}}
	servers := fakeServerLookup{srv: store.Server{
		ID:              "a11",
		HostnameAliases: []string{"a11.na2.truetick.gg"},
	}}
	repoint := newMoveDNSRepointer(dns, nodes, servers, "truetick.gg", true, func(string, ...any) {})

	err := repoint(context.Background(), "a11", "na-1")
	if err == nil {
		t.Fatal("want an error naming the alias that cannot be repointed, got nil")
	}
	if !strings.Contains(err.Error(), "a11.na2.truetick.gg") {
		t.Fatalf("error %q does not name the alias", err)
	}
}

// A server with no aliases at all must behave exactly as before this task:
// only the primary name is written.
func TestRepointWithoutAliasesIsUnchanged(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	nodes := fakeNodeIPs{ips: map[string]string{"eu-1": "203.0.113.10"}}
	servers := fakeServerLookup{srv: store.Server{ID: "plain"}}
	repoint := newMoveDNSRepointer(dns, nodes, servers, "truetick.gg", true, func(string, ...any) {})

	if err := repoint(context.Background(), "plain", "eu-1"); err != nil {
		t.Fatalf("repoint: %v", err)
	}
	if len(dns.Upserts) != 1 {
		t.Fatalf("wrote %d records, want exactly the primary", len(dns.Upserts))
	}
}

// Оператор обязан видеть в логе, что стало с записью — в ОБЕ стороны.
func TestMoveDNSRepointLogsWhatHappenedToTheRecord(t *testing.T) {
	for _, tc := range []struct {
		name, node, want string
	}{
		{"node with a public ip", "na-2", "198.51.100.20"},
		{"wildcard-covered node", "na-1", "wildcard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged []string
			dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
			repoint := newMoveDNSRepointer(dns, prodShapeNodes(), fakeServerLookup{}, "truetick.gg", true,
				func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
			if err := repoint(context.Background(), "a11", tc.node); err != nil {
				t.Fatalf("repoint: %v", err)
			}
			if len(logged) != 1 {
				t.Fatalf("exactly one line must record what happened to the record, got %v", logged)
			}
			for _, want := range []string{"a11.truetick.gg", tc.want} {
				if !strings.Contains(logged[0], want) {
					t.Fatalf("log line must contain %q, got %q", want, logged[0])
				}
			}
		})
	}
}

// A renamed server's held former primary is an alias like any other: a node
// move must repoint it too, or for the rest of its 30-day hold the old
// address points at the machine the server left (ADR-0083, spec §7).
func TestRepointPinsARenamedServersHeldName(t *testing.T) {
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	nodes := fakeNodeIPs{ips: map[string]string{"eu-5": "203.0.113.50"}}
	servers := fakeServerLookup{srv: store.Server{ID: "quince", HostnameAliases: []string{"maple.truetick.gg"}}}
	repoint := newMoveDNSRepointer(dns, nodes, servers, "truetick.gg", true, func(string, ...any) {})

	if err := repoint(context.Background(), "quince", "eu-5"); err != nil {
		t.Fatalf("repoint: %v", err)
	}
	if dns.Records["maple.truetick.gg"] != "203.0.113.50" || dns.Comments["maple.truetick.gg"] != clouddns.AliasPinComment {
		t.Fatalf("held name = %q (%q), want the new node IP pinned with %q", dns.Records["maple.truetick.gg"], dns.Comments["maple.truetick.gg"], clouddns.AliasPinComment)
	}
}
