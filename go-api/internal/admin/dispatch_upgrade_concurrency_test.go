package admin

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"forest/go-api/internal/config"
	"forest/go-api/internal/platform/postgres"
	usersvc "forest/go-api/internal/user"
)

// Race first readers against a populated installer database with no previous
// investigation or scoped-routing tables, constraints or guards.
func TestPostgresDispatchUpgradeConcurrentFirstReaders(t *testing.T) {
	f := newDispatchInstallerFixture(t, false)
	if err := postgres.EnsureDNSFailoverSchema(f.ctx, f.db); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO v2_dns_probe(name,token_hash,created_at,updated_at) VALUES('legacy probe',repeat('a',64),1,1)`)
	var clean bool
	if err := f.db.QueryRow(`SELECT to_regclass('v2_dispatch_investigation_group') IS NULL AND to_regclass('v2_entry_routing') IS NULL`).Scan(&clean); err != nil || !clean {
		t.Fatal("fixture is already migrated", err)
	}
	// Preserve every original column while permitting new columns to appear.
	columns := map[string]string{}
	for _, name := range []string{"v2_node_address_group", "v2_node_address_rule", "v2_node_address_binding", "v2_insider_rule", "v2_user", "v2_server_vmess", "v2_dns_probe"} {
		var projection string
		if err := f.db.QueryRow(`SELECT string_agg(quote_ident(attname),',' ORDER BY attnum) FROM pg_attribute
		   WHERE attrelid=to_regclass($1) AND attnum>0 AND NOT attisdropped`, name).Scan(&projection); err != nil {
			t.Fatal(err)
		}
		columns[name] = projection
	}
	snapshot := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for name, cols := range columns {
			var data string
			if err := f.db.QueryRow(`SELECT jsonb_agg(t ORDER BY t.id)::text FROM (SELECT ` + cols + ` FROM ` + quoteIdentifier(name) + `) t`).Scan(&data); err != nil {
				t.Fatal(name, err)
			}
			out[name] = data
		}
		return out
	}
	before := snapshot()
	start := make(chan struct{})
	errors := make(chan error, 24)
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			var err error
			switch i % 3 {
			case 0:
				err = postgres.EnsureNodeAddressSchema(f.ctx, f.db)
			case 1:
				err = NewDBService(config.Config{}, f.db).ensureNodeAddressSchema(f.ctx)
			case 2:
				_, err = usersvc.NewDBService(config.Config{}, f.db).DispatchEntries(f.ctx)
			}
			if err != nil {
				errors <- fmt.Errorf("first reader %d: %w", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("migration changed existing configuration or accounts")
	}
	var enabled bool
	if err := f.db.QueryRow(`SELECT enabled FROM v2_dispatch_investigation_settings WHERE id=1`).Scan(&enabled); err != nil || enabled {
		t.Fatal("upgrade enabled automation", enabled, err)
	}
	if err := f.db.QueryRow(`SELECT lifecycle_enabled FROM v2_dispatch_investigation_settings WHERE id=1`).Scan(&enabled); err != nil || enabled {
		t.Fatal("upgrade enabled lifecycle", enabled, err)
	}
	var scopes, bindings, guards int
	err := f.db.QueryRow(`SELECT (SELECT count(*) FROM v2_entry_scope),(SELECT count(*) FROM v2_entry_scope_member),
 (SELECT count(*) FROM pg_trigger WHERE tgrelid IN ('v2_entry_scope_member'::regclass,'v2_dispatch_investigation_group'::regclass,'v2_dispatch_investigation_member'::regclass)
 AND tgname IN ('entry_scope_guard_group','entry_scope_guard_move','entry_scope_guard_binding'))`).Scan(&scopes, &bindings, &guards)
	if err != nil || scopes != 0 || bindings != 0 || guards != 3 {
		t.Fatal("schema initialization must install all guards and leave routing unchanged", scopes, bindings, guards, err)
	}
	var unchanged bool
	err = f.db.QueryRow(`SELECT NOT enabled AND NOT auto_enabled AND NOT EXISTS(SELECT FROM v2_entry_assignment)
	 AND NOT EXISTS(SELECT FROM v2_entry_auto_checkpoint) AND NOT EXISTS(SELECT FROM v2_entry_first_qualification)
	 AND EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_entry_assignment'::regclass AND tgname='entry_scope_fk_assignment')
	 FROM v2_entry_routing WHERE id=1`).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatal("scoped routing changed during first read or guards are missing", err)
	}
}

func TestPostgresDispatchSchemaCanceledFirstAttemptCanRecover(t *testing.T) {
	f := newSplitIntegration(t)
	canceled, cancel := context.WithCancel(f.ctx)
	cancel()
	a := NewDBService(config.Config{}, f.db)
	u := usersvc.NewDBService(config.Config{}, f.db)
	if err := a.ensureNodeAddressSchema(canceled); err == nil {
		t.Fatal("canceled migration unexpectedly succeeded")
	}
	if _, err := u.DispatchEntries(canceled); err == nil {
		t.Fatal("canceled user migration unexpectedly succeeded")
	}
	if err := a.ensureNodeAddressSchema(f.ctx); err != nil {
		t.Fatalf("admin cached a transient schema failure: %v", err)
	}
	if _, err := u.DispatchEntries(f.ctx); err != nil {
		t.Fatalf("user service cached a transient schema failure: %v", err)
	}
}
