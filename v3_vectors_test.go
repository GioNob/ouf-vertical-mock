package main

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func TestV3CanonicalRevisionVectors(t *testing.T) {
	const at = "2026-11-29T12:00:00Z"
	const id = "v3-vector"
	changedAt, err := time.Parse(time.RFC3339, at)
	v3Require(t, err == nil, "invalid vector timestamp")
	seen := map[string]bool{}
	for _, vector := range []struct {
		revision int64
		decimal  string
	}{
		{9007199254740992, "9007199254740992"},
		{9007199254740993, "9007199254740993"},
		{math.MaxInt64, "9223372036854775807"},
	} {
		wire := fmt.Sprintf(`{"changedAt":"%s","id":"%s","op":"UPSERT","properties":{"id":"%s"},"revision":%s}`, at, id, id, vector.decimal)
		canonicalVector := fmt.Sprintf(`{"changedAt":"%s","id":"%s","op":"UPSERT","properties":{"id":"%s"},"revision":"%s"}`, at, id, id, vector.decimal)
		want := hashBytes([]byte(canonicalVector))
		received := v3JSON[v3Item](t, []byte(wire))
		mock := item{ID: id, Revision: vector.revision, Op: "UPSERT", ChangedAt: changedAt, Properties: object{"id": id}}
		v3Require(t, received.Revision == vector.revision && received.hash() == want && itemHash(mock) == want && !seen[want],
			"item vector does not preserve %s exactly", vector.decimal)
		seen[want] = true
		event := v3Key{epoch: "epoch-a", kind: "EVENT", id: id, revision: vector.revision}
		handoff := fmt.Sprintf(`["tenant","source","collection","epoch-a","EVENT","%s","%s",null,"publication"]`, id, vector.decimal)
		v3Require(t, event.handoff("collection", "publication") == "api:"+hashBytes([]byte(handoff)),
			"EVENT handoff vector disagrees at %s", vector.decimal)
		absence := v3Key{epoch: "epoch-a", kind: "ABSENCE", id: id, revision: vector.revision, generation: 7}
		handoff = fmt.Sprintf(`["tenant","source","collection","epoch-a","ABSENCE","%s","%s",7,"publication"]`, id, vector.decimal)
		v3Require(t, absence.handoff("collection", "publication") == "api:"+hashBytes([]byte(handoff)),
			"ABSENCE handoff vector disagrees at %s", vector.decimal)
	}
}

func TestV3FixtureJournal(t *testing.T) {
	l := newLabWithFixtures(t, true)
	if l.Format != "ouf.vertical-mock-journal.v2" {
		t.Fatal("fixture journal must declare v2")
	}
	const explicit = "edicole"
	base := l.command("inject", `{"collection":"edicole","kind":"create","id":"A","revision":9007199254740992}`)
	updated := l.inject(explicit, "update", "A")
	conflict := l.command("inject", `{"collection":"edicole","kind":"conflict","id":"A","revision":9007199254740992}`)
	currentConflict := l.inject(explicit, "conflict", "A")
	l.inject("cantieri", "create", "B")
	l.inject("cantieri", "hide", "B")
	l.command("inject", `{"collection":"edicole","kind":"create","id":"max","revision":9223372036854775807}`)
	l.restart()

	got := l.expected("collection=edicole")
	v3Require(t, len(got.Rows) == 5, "journal lost injected arrivals")
	for i, want := range []ledgerRow{base.Rows[0], updated.Rows[0], conflict.Rows[0], currentConflict.Rows[0]} {
		r := got.Rows[i]
		v3Require(t, r.Sequence == want.Sequence && r.ContentSha256 == want.ContentSha256 &&
			r.Epoch == want.Epoch && r.ContentSha256 == itemHash(r.Item), "ledger replay changed row %d", i+1)
	}
	row := got.Rows[4]
	v3Require(t, row.Item.Revision == math.MaxInt64 && row.ContentSha256 == itemHash(row.Item), "ledger truncated the maximum revision")
	l.request("POST", "/admin/inject", `{"collection":"edicole","kind":"update","id":"max"}`, "admin", 409)
	l.request("POST", "/admin/inject", `{"collection":"edicole","kind":"update","id":"A","revision":9223372036854775808}`, "admin", 400)
	v3Require(t, l.expected("collection=edicole").NextSince == got.NextSince, "failed revision changed the ledger")

	snapshot := l.page(itemsURL + "?mode=SNAPSHOT")
	v3Require(t, len(snapshot.Items) == 2 && snapshot.Items[0].ID == "A" && snapshot.Items[0].Revision == 9007199254740993 &&
		snapshot.Items[0].Op == "UPSERT", "discordant arrival changed the source's current state")
	const absence = "/collections/cantieri/items?mode=SNAPSHOT"
	v3Require(t, len(l.page(absence).Items) == 0, "restart lost snapshot visibility mask")
	l.inject("cantieri", "show", "B")
	visible := l.page(absence)
	v3Require(t, len(visible.Items) == 1 && visible.Items[0].Revision == 1, "visibility fixture changed the revision")
}
