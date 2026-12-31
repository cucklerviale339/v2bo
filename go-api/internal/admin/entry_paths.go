package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"forest/go-api/internal/platform/postgres"
	u "forest/go-api/internal/user"
)

const pathHold = u.EntryPathMigration + "_hold"

// The manifest contains selectors and source IDs, never a second user list.
// Only an explicitly reviewed conversion may infer existing attachments
// from historical addresses. A normal restart never publishes a manifest.
type EntryPathReport struct {
	Status   string `json:"status"`
	Members  int    `json:"relations"`
	Sources  int    `json:"sources"`
	Nodes    int    `json:"nodes"`
	Branches int    `json:"branches"`
	Rules    int    `json:"rules"`
}
type pathPlan struct {
	report           EntryPathReport
	origins          []string
	paths            []u.EntryPath
	proof            string
	publish, restore bool
}

func entryPathState(ctx context.Context, tx *sql.Tx) (active, hold bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_entry_migrations WHERE name=$1),
 EXISTS(SELECT FROM v2_entry_migrations WHERE name=$2)`, u.EntryPathMigration, pathHold).Scan(&active, &hold)
	return
}

// All selector alternatives, including disabled rules and hidden nodes, must
// be represented. A user can renew, change plan or start a different client.
func entryPathCandidates(ctx context.Context, tx *sql.Tx, configs []NodeAddressGroupRecord) ([]u.EntryPath, error) {
	nodes, err := routeNodes(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []u.EntryPath
	for _, key := range sortedRouteKeys(nodes) {
		n := nodes[key]
		if n.Independent {
			continue
		}
		out = append(out, u.NodeEntryPaths(key, n.Host)...)
	}
	for _, g := range configs {
		for _, r := range g.Rules {
			if r.ID > 0 && len(r.ExtraNodes) == 0 && strings.TrimSpace(r.Host) != "" {
				out = append(out, u.RuleEntryPath(r.ID, r.Host))
			}
		}
	}
	return out, nil
}

func reviewPaths(ctx context.Context, tx *sql.Tx, configs []NodeAddressGroupRecord, plans []scopePlan, rollback, automatic bool) (p pathPlan, err error) {
	active, hold, err := entryPathState(ctx, tx)
	if err != nil {
		return p, err
	}
	if active && hold {
		return p, errors.New("节点分配启用和回退标记冲突")
	}
	switch {
	case !active && rollback:
		p.report.Status = "未启用条件分配"
		return p, nil
	case !active && hold && automatic:
		p.report.Status = "已回退，等待手动确认"
		return p, nil
	case active && !rollback:
		p.report.Status = "已按编号分配"
		err = checkPathState(ctx, tx, &p.report)
		return p, err
	}
	p.report.Status = "按现有节点条件关联成员"
	p.publish = !rollback
	p.restore = rollback
	if rollback {
		p.report.Status = "仅恢复原地址匹配，保留分组和成员关联"
		if err = checkPathState(ctx, tx, &EntryPathReport{}); err != nil {
			return p, err
		}
	}
	// Project the retained rules after converting unambiguous memberships.
	projected := slices.Clone(configs)
	for i, g := range projected {
		for _, s := range plans {
			if s.old.ID == g.ID {
				projected[i] = s.next
				break
			}
		}
	}
	candidates, err := entryPathCandidates(ctx, tx, projected)
	if err != nil {
		return p, err
	}
	origins := map[string]bool{}
	var versions []string
	// The digest includes the relation version, current group, address scope
	// and generation. Backfill itself must not stamp a new observation epoch.
	err = scanRouteRows(ctx, tx, `SELECT m.origin_host,count(*),
 md5(string_agg(jsonb_build_array(m.user_id,m.link_id,`+scopeRelation+`)::text,',' ORDER BY m.link_id))
 FROM v2_dispatch_investigation_member m JOIN v2_dispatch_investigation_group g ON g.id=m.group_id
 GROUP BY m.origin_host ORDER BY m.origin_host`, func(rows *sql.Rows) error {
		var origin, proof string
		var n int
		if e := rows.Scan(&origin, &n, &proof); e != nil {
			return e
		}
		if origin == "" || origin == "*" || u.NormalizeDispatchHost(origin) != origin {
			return errors.New("业务组存在无效或未标准化的来源，已停止转换")
		}
		versions = append(versions, proof)
		p.report.Members += n
		origins[origin] = true
		p.origins = append(p.origins, origin)
		return nil
	})
	if err != nil {
		return p, err
	}
	p.report.Sources = len(origins)
	used := map[string]bool{}
	nodes := map[string]bool{}
	for _, v := range candidates {
		if !origins[v.Origin] {
			continue
		}
		p.paths = append(p.paths, v)
		used[v.Origin] = true
		if strings.HasPrefix(v.Selector, "rule/") {
			p.report.Rules++
		} else {
			nodes[v.Selector] = true
			if v.Slot > 0 {
				p.report.Branches++
			}
		}
	}
	p.report.Nodes = len(nodes)
	if len(used) > 0 {
		var ambiguous bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_dispatch_investigation_member m
   JOIN v2_dispatch_investigation_group g ON g.id=m.group_id WHERE g.active AND g.route_scope='business'
   AND m.origin_host=ANY($1::text[]) GROUP BY m.user_id,m.origin_host HAVING count(*)>1)`, sortedRouteKeys(used)).Scan(&ambiguous)
		if err != nil {
			return p, err
		}
		if ambiguous {
			return p, errors.New("同一成员的同一来源存在多条生效归属，请先核对")
		}
	}
	// An intentional new node, edit or detach must not be silently undone by
	// re-enabling reverse lookup. Compare every current alternative on rollback.
	if rollback {
		if err = verifyPathManifest(ctx, tx, p.paths); err != nil {
			return p, fmt.Errorf("当前分配和原地址匹配不等价，禁止回退: %w", err)
		}
	}
	p.proof = entryDigest([]any{u.EntryPathMigration, p.origins, versions, candidates, projected, active, hold})
	return p, nil
}

// Never repair an already published selector by scanning for equal addresses.
func checkPathState(ctx context.Context, tx *sql.Tx, r *EntryPathReport) error {
	var broken bool
	err := tx.QueryRowContext(ctx, `SELECT count(*),count(distinct m.source_id),COALESCE(bool_or(s.origin IS DISTINCT FROM m.origin_host),false)
 FROM v2_dispatch_investigation_member m LEFT JOIN v2_entry_source s ON s.id=m.source_id`).Scan(&r.Members, &r.Sources, &broken)
	if err != nil {
		return err
	}
	if broken {
		return errors.New("成员来源编号缺失或不一致，已停止更新")
	}
	return tx.QueryRowContext(ctx, `SELECT count(distinct selector) FILTER (WHERE selector NOT LIKE 'rule/%'),
 count(*) FILTER (WHERE slot>0),count(*) FILTER(WHERE selector LIKE 'rule/%') FROM v2_entry_branch`).Scan(&r.Nodes, &r.Branches, &r.Rules)
}

// Adding a column requires ACCESS EXCLUSIVE even with IF NOT EXISTS.
// Commit compatible empty tables and guards before converting any rows.
// Both readers use legacy assignments until publication in the next tx.
func preparePathSchema(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='3s';
 LOCK TABLE v2_entry_routing IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	if err = acquireInvestigationLock(ctx, tx, false); err != nil {
		return err
	}
	var needed bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_entry_routing WHERE id=1 AND NOT enabled)
 AND NOT (`+pathSchemaInstalled+`)`).Scan(&needed); err != nil || !needed {
		return err
	}
	if _, err = tx.ExecContext(ctx, postgres.EntryPathsDDL()); err != nil {
		return err
	}
	if err = verifyPathSchema(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

const pathSchemaInstalled = `to_regclass('v2_entry_branch') IS NOT NULL AND to_regclass('v2_entry_source') IS NOT NULL
 AND NOT EXISTS (SELECT FROM unnest(ARRAY['v2_node_address_rule','v2_server_vmess','v2_server_vless',
 'v2_server_shadowsocks','v2_server_trojan','v2_server_hysteria','v2_server_tuic','v2_server_anytls','v2_server_v2node']) t
 WHERE to_regclass(t) IS NOT NULL AND NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid=to_regclass(t)
 AND tgname='entry_branch_editor' AND tgenabled IN ('O','A')))
 AND EXISTS(SELECT FROM pg_constraint c
 JOIN pg_attribute m ON m.attrelid=c.conrelid AND c.conkey=ARRAY[m.attnum]
 JOIN pg_attribute s ON s.attrelid=c.confrelid AND c.confkey=ARRAY[s.attnum]
 WHERE c.contype='f' AND c.convalidated AND c.conrelid=to_regclass('v2_dispatch_investigation_member')
 AND m.attname='source_id' AND c.confrelid=to_regclass('v2_entry_source') AND s.attname='id')
 AND (SELECT count(*)=2 FROM pg_trigger WHERE tgrelid=to_regclass('v2_dispatch_investigation_member') AND tgname IN ('entry_source_batch','entry_source_identity') AND tgenabled IN ('O','A'))`

func verifyPathSchema(ctx context.Context, tx *sql.Tx) error {
	var ready bool
	if err := tx.QueryRowContext(ctx, "SELECT "+pathSchemaInstalled).Scan(&ready); err != nil {
		return err
	}
	if !ready {
		return errors.New("节点分配保护未启用，请核对来源外键及触发器")
	}
	return nil
}

const pathInput = `jsonb_to_recordset(COALESCE(NULLIF($1::jsonb,'null'::jsonb),'[]'::jsonb)) AS x(selector text,slot integer,definition text,origin text)`

func insertPathManifest(ctx context.Context, tx *sql.Tx, paths []u.EntryPath) error {
	if len(paths) == 0 {
		return nil
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_branch(selector,slot,source_id,definition)
 SELECT x.selector,x.slot,s.id,x.definition FROM `+pathInput+` JOIN v2_entry_source s ON s.origin=x.origin`, entryJSON(paths))
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e != nil || n != int64(len(paths)) {
		return errors.New("节点分配数量不一致")
	}
	return nil
}
func verifyPathManifest(ctx context.Context, tx *sql.Tx, paths []u.EntryPath) error {
	var changed bool
	err := tx.QueryRowContext(ctx, `WITH expected AS (SELECT * FROM `+pathInput+`),
 actual AS (SELECT selector,slot,definition,origin FROM v2_entry_branch b JOIN v2_entry_source s ON s.id=b.source_id)
 SELECT EXISTS((TABLE expected EXCEPT TABLE actual) UNION ALL (TABLE actual EXCEPT TABLE expected))`, entryJSON(paths)).Scan(&changed)
	if err != nil {
		return err
	}
	if changed {
		return errors.New("节点分配关系与预检不一致")
	}
	return nil
}
func applyPathPlan(ctx context.Context, tx *sql.Tx, p pathPlan) error {
	if !p.publish && !p.restore {
		return nil
	}
	if p.restore {
		if _, err := tx.ExecContext(ctx, "DELETE FROM v2_entry_migrations WHERE name=$1", u.EntryPathMigration); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM v2_entry_branch"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO v2_entry_migrations(name) VALUES($1)", pathHold)
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO v2_entry_source(origin) SELECT unnest($1::text[]) ON CONFLICT DO NOTHING`, p.origins); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE v2_dispatch_investigation_member m SET source_id=s.id FROM v2_entry_source s
 WHERE m.origin_host=s.origin AND m.source_id IS DISTINCT FROM s.id`); err != nil {
		return err
	}
	if err := insertPathManifest(ctx, tx, p.paths); err != nil {
		return err
	}
	if err := verifyPathManifest(ctx, tx, p.paths); err != nil {
		return err
	}
	var report EntryPathReport
	if err := checkPathState(ctx, tx, &report); err != nil {
		return err
	}
	report.Status = p.report.Status
	if report != p.report {
		return errors.New("成员数量或节点分配与预检不一致")
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM v2_entry_migrations WHERE name=$1", pathHold); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO v2_entry_migrations(name) VALUES($1)", u.EntryPathMigration)
	return err
}

// A genuinely new business source is created by the original admission
// workflow, never by editing an address or rendering a subscription. Bind
// only its initial selectors. Re-admission cannot claim a new same-name node.
func admitEntrySource(ctx context.Context, tx *sql.Tx, origin string) error {
	active, _, err := entryPathState(ctx, tx)
	if err != nil || !active {
		return err
	}
	if origin == "" || origin == "*" || u.NormalizeDispatchHost(origin) != origin {
		return errors.New("新成员来源无效")
	}
	var id int64
	err = tx.QueryRowContext(ctx, "INSERT INTO v2_entry_source(origin) VALUES($1) ON CONFLICT DO NOTHING RETURNING id", origin).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	configs, err := listAddressConfig(ctx, tx, nil)
	if err != nil {
		return err
	}
	candidates, err := entryPathCandidates(ctx, tx, configs)
	if err != nil {
		return err
	}
	var attached []u.EntryPath
	for _, v := range candidates {
		if v.Origin == origin {
			attached = append(attached, v)
		}
	}
	return insertPathManifest(ctx, tx, attached)
}

// Only reinstating a previously reviewed rule or explicitly releasing a
// membership can restore a rule attachment. A newly created direct rule with
// an identical address must otherwise remain direct.
func restoreRulePaths(ctx context.Context, tx *sql.Tx, restored []NodeAddressRuleRecord) error {
	active, _, err := entryPathState(ctx, tx)
	if err != nil || !active {
		return err
	}
	var paths []u.EntryPath
	for _, r := range restored {
		if r.ID > 0 && len(r.ExtraNodes) == 0 && r.Host != "" {
			paths = append(paths, u.RuleEntryPath(r.ID, r.Host))
		}
	}
	if len(paths) == 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO v2_entry_branch(selector,slot,source_id,definition)
 SELECT x.selector,x.slot,s.id,x.definition FROM `+pathInput+` JOIN v2_entry_source s ON s.origin=x.origin
 ON CONFLICT (selector,slot) DO NOTHING`, entryJSON(paths))
	return err
}

// A later conversion of an unconverted group must also honor the path
// manifest. Never bind an unrelated new address rule by equal text.
func rulePathOrigins(ctx context.Context, tx *sql.Tx, rules []u.AddressRuleSpec) (map[int64]string, error) {
	active, _, err := entryPathState(ctx, tx)
	if err != nil || !active {
		return nil, err
	}
	var paths []u.EntryPath
	ids := map[string]int64{}
	for _, r := range rules {
		if r.ID > 0 && len(r.ExtraNodes) == 0 {
			v := u.RuleEntryPath(r.ID, r.Host)
			ids[v.Selector] = r.ID
			paths = append(paths, v)
		}
	}
	out := map[int64]string{}
	err = scanRouteRows(ctx, tx, `SELECT b.selector,s.origin FROM `+pathInput+` JOIN v2_entry_branch b USING(selector,slot,definition)
 JOIN v2_entry_source s ON s.id=b.source_id`, func(r *sql.Rows) error {
		var key, origin string
		if e := r.Scan(&key, &origin); e != nil {
			return e
		}
		out[ids[key]] = origin
		return nil
	}, entryJSON(paths))
	return out, err
}

func addressRulePaths(ctx context.Context, tx *sql.Tx, g NodeAddressGroupRecord) (map[int64]string, error) {
	var rules []u.AddressRuleSpec
	for _, r := range g.Rules {
		rules = append(rules, u.AddressRuleSpec{ID: r.ID, Host: r.Host, ExtraNodes: r.ExtraNodes})
	}
	return rulePathOrigins(ctx, tx, rules)
}

// Discover and enrol through one writer. An uncorrelated subquery reads
// the source once for the complete roster, including a large first batch.
func enrolBusinessMembers(ctx context.Context, tx *sql.Tx, root, group int64, origin string, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	var conflict bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM v2_dispatch_global_member w
 JOIN v2_dispatch_investigation_group g ON g.id=w.group_id WHERE w.user_id=ANY($1::bigint[])
 AND g.active AND `+routeFeedbackSQL+`)`, ids).Scan(&conflict); err != nil {
		return err
	}
	if conflict {
		return splitEditInvalid("待接收成员已在手动反馈名单中，请重新核对")
	}
	if err := insertBusinessMembers(ctx, tx, root, group, origin, ids); err != nil {
		return err
	}
	return bindAdmittedMembers(ctx, tx, root, origin, ids)
}

// A node's direct monitoring roster must never claim a separate address rule.
func insertBusinessMembers(ctx context.Context, tx *sql.Tx, root, group int64, origin string, ids []int64) error {
	if err := admitEntrySource(ctx, tx, origin); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO v2_dispatch_investigation_member(root_id,origin_host,user_id,group_id,source_id)
 SELECT $1,$2,uid,$3,(SELECT id FROM v2_entry_source WHERE origin=$2) FROM unnest($4::bigint[]) AS x(uid)`, root, origin, group, ids); err != nil {
		return err
	}
	return nil
}
