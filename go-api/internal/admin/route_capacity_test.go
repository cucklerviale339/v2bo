package admin

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"
)

// The ordinary fast suite already covers correctness on small rosters.
// Include the PostgreSQL data load, projections, preview and JSON transport
// at a real administrative size when the disposable load suite is requested.
func TestPostgresRouteLargeBoardAndBulkPreview(t *testing.T) {
	if os.Getenv("FOREST_ADDRESS_LOAD_TEST") != "1" {
		t.Skip("load test disabled")
	}
	f := startRouteAdmin(t)
	scopedFixtureEdit(t, f.splitIntegration, `
 INSERT INTO v2_user(id,email,password,uuid,token,group_id,plan_id,transfer_enable,created_at,updated_at)
 SELECT i,'load-'||i||'@example.invalid','disabled',md5(i::text)::uuid,md5(i::text),1,1,1000000,1,1 FROM generate_series(10001,26000) i;
 INSERT INTO v2_server_vmess(id,group_id,name,host,port,server_port,rate,network,"show",created_at,updated_at)
 SELECT i,'[1]','测试节点 · 线路 '||i,'base.example','18443',18443,'1','tcp',1,1,1 FROM generate_series(1001,1299) i;
 INSERT INTO v2_node_address_binding(address_group_id,server_type,server_id,created_at,updated_at)
 SELECT 1,'vmess',i,1,1 FROM generate_series(1001,1299) i;
 INSERT INTO v2_dispatch_investigation_group(id,root_id,name,kind,host,monitor_id,epoch_at,created_at,address_id,policy)
 SELECT i,i,'group '||i,'observation','group-'||i||'.example',0,1,1,1,'smart' FROM generate_series(501,580)i;
 INSERT INTO v2_entry_assignment(address_id,user_id,group_id,updated_at,source)
 SELECT 1,i,501+(i-10001)%80,1,'manual' FROM generate_series(10001,26000) i;`)
	start := time.Now()
	board := f.board(1)
	if board.Breakdown.Expected != 16002 || len(board.Nodes) != 300 || len(board.Groups) != 81 {
		t.Fatal("board counts", board.Breakdown, len(board.Nodes), len(board.Groups))
	}
	t.Log("board", time.Since(start))
	input := make([]string, 16000)
	for i := range input {
		input[i] = strconv.Itoa(10001 + i)
	}
	start = time.Now()
	selection, err := f.s.RoutePlanRead(f.ctx, "selection", RouteQuery{Address: 1, Valid: true, Selection: input})
	if err != nil {
		t.Fatal(err)
	}
	sel := selection.(RouteSelection)
	if len(sel.IDs) != 16000 || len(sel.Missing) != 0 || sel.Assigned != 16000 {
		t.Fatal("partial exact roster", len(sel.IDs), len(sel.Missing), sel.Assigned)
	}
	t.Log("paste full roster", time.Since(start))
	start = time.Now()
	members := f.members(RouteQuery{User: 10200, Address: 1})
	if members.Total != 1 || len(members.Items[0].Routes) != 300 {
		t.Fatal("partial user result")
	}
	t.Log("one account", time.Since(start))
	start = time.Now()
	c := RouteCommand{Mode: "preview", Action: "insider", Insider: &RouteInsider{Name: "full-range override", Host: "only.example", Ranges: []string{"10001-26000"}}, Note: "人工核对合成数据", AcceptUnknown: true}
	p := f.preview(c)
	if p.Total != 16000 || p.Changed != 16000 || len(p.Blocked) != 0 || p.Committed {
		t.Fatal(p.Total, p.Changed, p.Blocked)
	}
	t.Log("full-range preview", time.Since(start))
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("preview including transport encoding %v; size=%d bytes", time.Since(start), len(raw))
	if len(raw) > 16<<20 {
		t.Fatal("repeated node descriptions made the preview too large")
	}
	if len(p.NodeSets) != 1 || len(p.NodeSets[0]) != 300 || len(p.Items) != 16000 || p.Items[0].NodeSet != 1 || p.Items[15999].NodeSet != 1 {
		t.Fatal("missing per-account node list")
	}
	var changes int
	if err := f.db.QueryRow("SELECT count(*) FROM v2_entry_change").Scan(&changes); err != nil || changes != 0 {
		t.Fatal("preview wrote data", err, changes)
	}
	start = time.Now()
	c.Mode = "apply"
	c.Revision = p.Revision
	c.Request = "test-route-capacity-123456789"
	v, err := f.s.ManageRoutes(f.ctx, c)
	if err != nil || !v.Committed || v.Changed != 16000 {
		t.Fatal("commit", err, v.Committed, v.Changed)
	}
	t.Log("full-range commit", time.Since(start))
	again, err := f.s.ManageRoutes(f.ctx, c)
	if err != nil || again.ID != v.ID || len(again.NodeSets) != 1 || len(again.NodeSets[0]) != 300 {
		t.Fatal("duplicate", err)
	}
	history, err := f.s.RoutePlanRead(f.ctx, "change", RouteQuery{Change: v.ID})
	if err != nil {
		t.Fatal(err)
	}
	h := history.(routeDetail)
	if h.Change.ID != v.ID || len(h.NodeSets) != 1 || len(h.NodeSets[0]) != 300 || len(h.Items) != 16000 || h.Items[0].NodeSet != 1 || h.Items[15999].NodeSet != 1 {
		t.Fatal("history")
	}
	if err := f.db.QueryRow("SELECT count(*) FROM v2_entry_change").Scan(&changes); err != nil || changes != 1 {
		t.Fatal("unexpected number of committed changes", err, changes)
	}
	start = time.Now()
	b := f.board(1)
	if b.Breakdown.Covered != 16000 || b.Breakdown.Expected != 2 {
		t.Fatal("counts after bulk assignment", b.Breakdown)
	}
	t.Log("board after change", time.Since(start))
	// Each user gets ten receipts from the same rule. The board has one
	// destination, not ten recipients per user. Personal history still
	// distinguishes the ten rows.
	f.exec(`INSERT INTO v2_entry_receipt(user_id,node,address_id,rule_id,source,host,port,epoch,precise,delivered_at)
 SELECT uid,'vmess-'||node,1,$1,'insider','only.example',18443,1,true,$2
 FROM generate_series(10001,26000) uid CROSS JOIN generate_series(1001,1010) node`, v.Group, time.Now().Unix()-10)
	start = time.Now()
	b = f.board(1)
	seen := 0
	for _, ref := range b.References {
		if ref.Host == "only.example" && ref.Source == "insider" && ref.Address == 1 {
			seen++
			if ref.Actual != 16000 || ref.Users != 16000 || ref.Nodes != 300 {
				t.Fatal("double-counted receipt dimensions", ref)
			}
		}
	}
	if seen != 1 {
		t.Fatal("missing reference", seen)
	}
	t.Log("board with 160000 receipts", time.Since(start))
	start = time.Now()
	detail := f.members(RouteQuery{User: 10200, Address: 1})
	if detail.Total != 1 || len(detail.Items[0].Receipts) != 10 || detail.Items[0].Actual != 10 || len(detail.Items[0].Routes) != 300 {
		t.Fatal("wrong personal receipt scope")
	}
	t.Log("personal history with 160000 receipts", time.Since(start))
	start = time.Now()
	audited := f.members(RouteQuery{Filter: "actual", Valid: true, All: true, Address: 1, Rule: v.Group, Source: "insider", Host: "only.example"})
	if audited.Total != 16000 || len(audited.IDs) != 16000 {
		t.Fatal("actual roster mismatch", audited.Total)
	}
	t.Log("deduplicated receipt roster", time.Since(start))
}

func TestRouteCompactPreservesDistinctNodeLists(t *testing.T) {
	var r RouteResult
	for i := 0; i < 4100; i++ {
		nodes := []string{"a", "bc"}
		if i%2 == 0 {
			nodes = []string{"ab", "c"}
		}
		r.Items = append(r.Items, RouteImpact{User: int64(i + 1), Nodes: nodes})
	}
	r.compactNodes()
	r.compactNodes()
	if len(r.NodeSets) != 2 || r.Items[0].NodeSet != 1 || r.Items[1].NodeSet != 2 || r.NodeSets[0][0] != "ab" || r.NodeSets[1][1] != "bc" {
		t.Fatal("node sets changed", len(r.NodeSets))
	}
}
