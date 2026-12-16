package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	adminsvc "forest/go-api/internal/admin"
)

func runMigrateRoutes(args []string) error {
	flags := flag.NewFlagSet("migrate-routes", flag.ContinueOnError)
	scope := flags.Int64("scope", 0, "old site-wide and unbound groups: target address group ID")
	groups := flags.String("groups", "", "per-group scope mapping, e.g. 27=1,14=2")
	rollback := flags.Bool("rollback", false, "preview reversal of a switch with no later edits")
	confirm := flags.String("confirm", "", "apply only this reviewed comparison digest")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *scope < 0 || *confirm != "" && len(*confirm) != 64 {
		return errors.New("无效参数，请先预览并核对完整摘要")
	}
	if *rollback && (*scope != 0 || *groups != "") {
		return errors.New("回退不能同时指定新的迁入范围")
	}
	opts := adminsvc.RouteMigration{Scope: *scope, Rollback: *rollback, Confirm: *confirm, GroupScopes: map[int64]int64{}}
	if *groups != "" {
		for _, entry := range strings.Split(*groups, ",") {
			a, b, ok := strings.Cut(entry, "=")
			id, errA := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
			address, errB := strconv.ParseInt(strings.TrimSpace(b), 10, 32)
			if !ok || errA != nil || errB != nil || id <= 0 || address <= 0 || opts.GroupScopes[id] != 0 {
				return errors.New("分组到范围的对应关系重复或无效")
			}
			opts.GroupScopes[id] = address
		}
	}
	dsn, err := resolveDSN("")
	if err != nil {
		return err
	}
	db, err := openDB(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	report, err := adminsvc.MigrateRoutes(context.Background(), db, opts)
	if err != nil {
		return fmt.Errorf("下发迁移未完成: %w", err)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}
