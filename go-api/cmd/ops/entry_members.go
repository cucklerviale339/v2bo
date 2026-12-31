package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"

	adminsvc "forest/go-api/internal/admin"
)

func printEntryMembers(r adminsvc.EntryMemberReport) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func runEntryMembers(args []string) error {
	flags := flag.NewFlagSet("entry-members", flag.ContinueOnError)
	dsn := flags.String("dsn", "", "PostgreSQL DSN")
	var opt adminsvc.EntryMemberOptions
	flags.Int64Var(&opt.Address, "group", 0, "仅指定地址组，省略时核对全部")
	flags.BoolVar(&opt.Paths, "paths", false, "同时核对全站条件分配和手动反馈独立名单，搭配 --rollback 时仅回退条件分配")
	flags.BoolVar(&opt.Rollback, "rollback", false, "恢复未变化的原规则")
	flags.StringVar(&opt.Confirm, "confirm", "", "提交此前核对过的摘要，默认只读")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var selected bool
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "group" {
			selected = true
		}
	})
	if flags.NArg() != 0 || (selected && (opt.Address <= 0 || opt.Paths)) {
		return errors.New("入口转换参数无效")
	}
	resolvedDSN, err := resolveDSN(*dsn)
	if err != nil {
		return err
	}
	db, err := openDB(resolvedDSN)
	if err != nil {
		return err
	}
	defer db.Close()
	report, err := adminsvc.ReviewEntryMembers(context.Background(), db, opt)
	if err != nil {
		return err
	}
	return printEntryMembers(report)
}
