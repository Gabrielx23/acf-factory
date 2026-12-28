package audit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenPermissionsWALAndAppendOnlyTriggers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	dbPath := filepath.Join(dir, DBFileName)
	info, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("Stat(%s): %v", dbPath, err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("db mode = %04o; want 0600", info.Mode().Perm())
	}

	var mode string
	if err := store.db.QueryRow("PRAGMA journal_mode;").Scan(&mode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Fatalf("journal_mode = %q; want wal", mode)
	}

	ctx := context.Background()
	ev, err := store.Append(ctx, Event{Kind: KindSessionStart, ClientID: "client-a", Summary: "started session"})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}

	if _, err := store.db.ExecContext(ctx, "UPDATE audit_events SET summary = 'tampered' WHERE id = ?", ev.ID); err == nil {
		t.Fatal("expected UPDATE on audit_events to be refused")
	}
	if _, err := store.db.ExecContext(ctx, "DELETE FROM audit_events WHERE id = ?", ev.ID); err == nil {
		t.Fatal("expected DELETE on audit_events to be refused")
	}
	if _, err := store.db.ExecContext(ctx, "INSERT OR REPLACE INTO audit_events (id, ts, kind, summary) VALUES (?, ?, ?, ?)", ev.ID, ev.TS.Format(time.RFC3339Nano), string(ev.Kind), "replaced"); err == nil {
		t.Fatal("expected INSERT OR REPLACE on audit_events to be refused")
	}

	if _, err := Open(""); err == nil || errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("Open(\"\") err = %v; want non-ErrInvalidEvent error", err)
	}

	symDir := t.TempDir()
	target := filepath.Join(symDir, "real.db")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(symDir, DBFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(symDir); err == nil {
		t.Fatal("expected Open to refuse symlinked factory.db")
	}
}

func TestAppendValidationAndFilteredQuery(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	if _, err := store.Append(ctx, Event{Kind: KindSessionStart}); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("missing summary err = %v; want ErrInvalidEvent", err)
	}
	if _, err := store.Append(ctx, Event{Kind: EventKind("bad kind token=abc"), Summary: "x"}); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("invalid kind err = %v; want ErrInvalidEvent", err)
	}
	if _, err := store.Query(ctx, Filter{Limit: -1}); !errors.Is(err, ErrInvalidFilter) {
		t.Fatalf("negative limit err = %v; want ErrInvalidFilter", err)
	}

	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	inputs := []Event{
		{TS: base, Kind: KindSessionStart, ClientID: "client-a", SessionID: "s1", Actor: "user", Summary: "start s1"},
		{TS: base.Add(time.Second), Kind: KindBrokerDecision, ClientID: "client-a", SessionID: "s1", Actor: "broker", Summary: "allow fetch", Details: map[string]any{"op": "fetch"}},
		{TS: base.Add(2 * time.Second), Kind: KindACFStatusFlip, ClientID: "client-b", SessionID: "s2", Actor: "agent", Summary: "flip T-16"},
		{TS: base.Add(3 * time.Second), Kind: KindSnapshotRestore, ClientID: "client-a", SessionID: "s1", Actor: "user", Summary: "restored snapshot"},
	}
	var ids []int64
	for _, in := range inputs {
		got, err := store.Append(ctx, in)
		if err != nil {
			t.Fatalf("Append(%s): %v", in.Summary, err)
		}
		ids = append(ids, got.ID)
	}

	byClient, err := store.Query(ctx, Filter{ClientID: "client-a", Limit: 2})
	if err != nil || len(byClient) != 2 || byClient[0].ID != ids[3] || byClient[1].ID != ids[1] {
		t.Fatalf("byClient = %+v err=%v; want ids [%d %d]", byClient, err, ids[3], ids[1])
	}

	paged, err := store.Query(ctx, Filter{ClientID: "client-a", BeforeID: ids[3], Limit: 2})
	if err != nil || len(paged) != 2 || paged[0].ID != ids[1] || paged[1].ID != ids[0] {
		t.Fatalf("paged = %+v err=%v; want ids [%d %d]", paged, err, ids[1], ids[0])
	}

	byKind, err := store.Query(ctx, Filter{Kind: KindACFStatusFlip})
	if err != nil || len(byKind) != 1 || byKind[0].ClientID != "client-b" {
		t.Fatalf("byKind = %+v err=%v", byKind, err)
	}
}

func TestSecretScrubbingS20(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	type nestedPayload struct {
		Note   string `json:"note"`
		APIKey string `json:"api_key"`
	}

	secrets := []string{
		"sk-ant-secretvalue123456",
		"ghp_supersecretgithubtoken12345",
		"my-bearer-secret-999",
		"raw-api-key-value",
		"cookie-secret-val",
		"env-anthropic-secret-1",
		"env-github-secret-2",
		"cookie-token-secret-3",
		"hyphen-header-secret-4",
		"quoted-token-secret-5",
		"quoted-apikey-secret-6",
		"dXNlcjpwYXNz",
		"map-string-secret-7",
		"struct-note-secret-8",
		"struct-apikey-secret-9",
		"header-type-secret-10",
	}
	ev, err := store.Append(context.Background(), Event{
		Kind:    KindBrokerDecision,
		Actor:   `Authorization: "Basic ` + secrets[11] + `"`,
		Summary: `rejected http://127.0.0.1/?token=` + secrets[0] + ` ANTHROPIC_API_KEY=` + secrets[5] + ` GITHUB_TOKEN="` + secrets[6] + `" acf_factory_token=` + secrets[7] + ` X-API-Key: ` + secrets[8] + ` token="` + secrets[9] + `" api_key='` + secrets[10] + `'`,
		Details: map[string]any{
			"api_key":       secrets[3],
			"Authorization": "Bearer " + secrets[2],
			"nested": map[string]any{
				"cookie": secrets[4],
				"note":   "used Bearer " + secrets[2] + " and " + secrets[0],
			},
			"args":       []any{"token=" + secrets[1]},
			"str_map":    map[string]string{"api_key": secrets[12], "env": "GITHUB_TOKEN=" + secrets[6]},
			"struct_val": nestedPayload{Note: "token=" + secrets[13], APIKey: secrets[14]},
			"headers":    http.Header{"X-Api-Key": []string{secrets[15]}},
		},
	})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}

	var rawDetails string
	if err := store.db.QueryRow("SELECT details_json FROM audit_events WHERE id = ?", ev.ID).Scan(&rawDetails); err != nil {
		t.Fatalf("select details_json: %v", err)
	}
	rows, err := store.Query(context.Background(), Filter{Limit: 10})
	if err != nil || len(rows) != 1 {
		t.Fatalf("Query: len=%d err=%v", len(rows), err)
	}
	returnedDetails, _ := json.Marshal(ev.Details)
	combined := rows[0].Actor + " " + rows[0].Summary + " " + rawDetails + " " + string(returnedDetails)
	for _, s := range secrets {
		if strings.Contains(combined, s) {
			t.Fatalf("secret %q leaked into audit log: %s", s, combined)
		}
	}
	if !strings.Contains(combined, redacted) {
		t.Fatalf("expected %s marker in %s", redacted, combined)
	}
}
