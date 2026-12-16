package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"forest/go-api/internal/platform/postgres"
	u "forest/go-api/internal/user"
	"sort"
	"strconv"
	"strings"
)

const routeDisabled = "本站还未启用分组下发"
const routeRetired = "此操作已迁移，请从备用监控的谁是卧底或节点管理重新预览"

type RouteCommand struct {
	autoProof          autoFailureProof
	autoPoolPort       int64
	Mode               string        `json:"mode"`
	Revision           string        `json:"revision"`
	Request            string        `json:"request"`
	Action             string        `json:"action"`
	Address            int64         `json:"address"`
	Group              int64         `json:"group"`
	Target             int64         `json:"target"`
	Groups             []int64       `json:"groups"`
	Users              []int64       `json:"users"`
	Nodes              []string      `json:"nodes"`
	Name               string        `json:"name"`
	Host               string        `json:"host"`
	Policy             string        `json:"policy"`
	Note               string        `json:"note"`
	Hours              int64         `json:"hours"`
	Event              int64         `json:"event"`
	Enabled            bool          `json:"enabled"`
	AcceptUnknown      bool          `json:"accept_unknown"`
	Shared             bool          `json:"shared"`
	Insider            *RouteInsider `json:"insider,omitempty"`
	Server             *RouteServer  `json:"server,omitempty"`
	ExpectedRevision   int64         `json:"-"`
	ExpectedGeneration int64         `json:"-"`
	EvidenceAt         int64         `json:"-"`
	Evidence           string        `json:"-"`
	ReserveHost        string        `json:"-"`
}

type RouteInsider struct {
	ExcludeIndependent *bool    `json:"exclude_independent,omitempty"`
	ID                 *int64   `json:"id"`
	Name               string   `json:"name"`
	Host               string   `json:"host"`
	IDs                []string `json:"match_user_ids"`
	Ranges             []string `json:"match_user_id_ranges"`
	Extras             []string `json:"extra_nodes"`
	Position           string   `json:"extra_nodes_position"`
	Enabled            *int64   `json:"enabled"`
}

type RouteServer struct {
	Type   string         `json:"type"`
	ID     int64          `json:"id"`
	Values map[string]any `json:"values"`
}

type RouteQuery struct {
	Feedback                           bool
	Address, Group, User, Rule, Change int64
	Page, Size, Hours                  int
	All, History, Valid, Unbound       bool
	Filter, Search, Host, Source       string
	UA                                 *string
	Selection                          []string
}

type RouteState struct {
	PromotionPaused          bool  `json:"promotion_paused"`
	PromotionObservationOnly bool  `json:"promotion_observation_only"`
	Enabled                  bool  `json:"enabled"`
	AutoEnabled              bool  `json:"auto_enabled"`
	At                       int64 `json:"at"`
	Snapshot                 int64 `json:"snapshot"`
	Epoch                    int64 `json:"epoch"`
	Revision                 int64 `json:"revision"`
	Switched                 int64 `json:"switched_at"`
	GlobalVersion            int64 `json:"insider_version"`
	NodeVersion              int64 `json:"node_version"`
}

type RouteScope struct {
	PromotionPaused bool   `json:"promotion_paused"`
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Nodes           int    `json:"nodes"`
	Defaults        int    `json:"defaults"`
	Assigned        int    `json:"assigned"`
	Expected        int    `json:"expected"`
	ReceiveGroup    int64  `json:"receive_group"`
	Enabled         bool   `json:"enabled"`
}
type RouteGroup struct {
	ManualOnly      bool    `json:"manual_only"`
	Defaults        int     `json:"defaults"`
	RosterFrozen    bool    `json:"roster_frozen"`
	PromotionReason string  `json:"promotion_reason"`
	ID              int64   `json:"id"`
	Address         int64   `json:"address"`
	Root            int64   `json:"root"`
	Parent          int64   `json:"parent"`
	Name            string  `json:"name"`
	Host            string  `json:"host"`
	NormalHost      string  `json:"normal_host"`
	TemporaryHost   string  `json:"temporary_host"`
	Kind            string  `json:"kind"`
	Role            string  `json:"role"`
	Policy          string  `json:"policy"`
	Active          bool    `json:"active"`
	Total           int     `json:"total"`
	Expected        int     `json:"expected"`
	Actual          int     `json:"actual"`
	Covered         int     `json:"covered"`
	FeedbackCovered int     `json:"feedback_covered"`
	Inactive        int     `json:"inactive"`
	Hidden          int     `json:"hidden"`
	Unknown         int     `json:"unknown"`
	Health          string  `json:"health"`
	CheckPort       int64   `json:"check_port,omitempty"`
	ReviewAt        int64   `json:"review_at"`
	Note            string  `json:"note"`
	Revision        int64   `json:"revision"`
	Generation      int64   `json:"generation"`
	Origins         []int64 `json:"origin_ids"`
	AutoReason      string  `json:"auto_reason"`
	AutoStatus      string  `json:"auto_status"`
	HealthySince    int64   `json:"healthy_since"`
	CheckedAt       int64   `json:"checked_at"`
	Monitor         int64   `json:"-"`
	FirstAt         int64   `json:"since"`
}
type RouteNode struct {
	Rate         string `json:"rate,omitempty"`
	permissions  u.RouteNodePermissions
	profile      string
	implicitName bool
	Key          string `json:"key"`
	Name         string `json:"name"`
	Address      int64  `json:"address"`
	Host         string `json:"host"`
	Port         string `json:"port"`
	Visible      bool   `json:"visible"`
	Independent  bool   `json:"independent"`
	Version      int64  `json:"version"`
}
type RouteChange struct {
	Sources     []int64 `json:"source_groups,omitempty"`
	Moved       int     `json:"moved,omitempty"`
	Remaining   int     `json:"remaining,omitempty"`
	Reserved    string  `json:"reserve_host,omitempty"`
	ID          int64   `json:"id"`
	Address     int64   `json:"address"`
	Group       int64   `json:"group"`
	Action      string  `json:"action"`
	At          int64   `json:"at"`
	Note        string  `json:"note"`
	Users       int     `json:"users"`
	Changed     int     `json:"changed"`
	Recoverable bool    `json:"recoverable"`
	Actor       int64   `json:"actor"`
	From        string  `json:"from"`
	To          string  `json:"to"`
	Marked      int64   `json:"marked_at"`
	Closed      int64   `json:"closed_at"`
	Event       int64   `json:"event"`
}
type RouteRef struct {
	Configured bool   `json:"configured"`
	Host       string `json:"host"`
	Source     string `json:"source"`
	Group      int64  `json:"group"`
	Address    int64  `json:"address"`
	Rule       int64  `json:"rule"`
	Users      int    `json:"users"`
	Actual     int    `json:"actual"`
	Health     string `json:"health"`
	CheckPort  int64  `json:"check_port,omitempty"`
	Nodes      int    `json:"nodes"`
}
type RouteRuleCount struct {
	ID    int64 `json:"id"`
	Count int   `json:"count"`
}
type RouteCarrier struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Carrier string `json:"carrier"`
}

// RouteBreakdown partitions valid accounts for the selected scope. Each
// category uses the same status as the corresponding members query.
// FeedbackCovered is a subset of Covered, kept separate for drill-down.
type RouteBreakdown struct {
	Valid           int `json:"valid"`
	Covered         int `json:"covered"`
	FeedbackCovered int `json:"feedback_covered"`
	Expected        int `json:"expected"`
	Defaults        int `json:"defaults"`
	Unknown         int `json:"unknown"`
	Hidden          int `json:"hidden"`
}
type RouteBoard struct {
	Feedback  []*RouteGroup  `json:"feedback"`
	Breakdown RouteBreakdown `json:"breakdown"`
	Carriers  []RouteCarrier `json:"carriers"`
	RouteState
	Address    int64            `json:"address"`
	Scopes     []*RouteScope    `json:"scopes"`
	Groups     []*RouteGroup    `json:"groups"`
	Nodes      []*RouteNode     `json:"nodes"`
	Events     []RouteChange    `json:"events"`
	Changes    []RouteChange    `json:"changes"`
	References []*RouteRef      `json:"references"`
	Insiders   []RouteRuleCount `json:"insiders"`
	Issues     []string         `json:"issues"`
	Complete   bool             `json:"complete"`
	Since      int64            `json:"since"`
}
type RouteLine struct {
	Node    string `json:"node"`
	Name    string `json:"name"`
	Address int64  `json:"address"`
	Group   int64  `json:"group"`
	Host    string `json:"host"`
	Source  string `json:"source"`
	Rule    int64  `json:"rule"`
	Reason  string `json:"reason"`
	Unknown bool   `json:"unknown"`
	Port    int64  `json:"port"`
}
type RouteMember struct {
	Conditional   bool           `json:"conditional,omitempty"`
	FeedbackGroup int64          `json:"feedback_group,omitempty"`
	Base          []RouteLine    `json:"base_routes,omitempty"`
	Downloadable  bool           `json:"downloadable,omitempty"`
	Restrictions  []int64        `json:"restricted_by,omitempty"`
	ID            int64          `json:"id"`
	Email         string         `json:"email"`
	Group         int64          `json:"group"`
	Status        string         `json:"status"`
	Valid         bool           `json:"valid"`
	Routes        []RouteLine    `json:"routes"`
	Under         []RouteLine    `json:"under_routes,omitempty"`
	Receipts      []RouteReceipt `json:"receipts,omitempty"`
	Actual        int            `json:"actual"`
	Reason        string         `json:"reason"`
}
type RouteReceipt struct {
	Host    string `json:"host"`
	Node    string `json:"node"`
	Source  string `json:"source"`
	Rule    int64  `json:"rule"`
	Address int64  `json:"address"`
	Group   int64  `json:"group"`
	Port    int64  `json:"port"`
	Count   int64  `json:"count"`
	LastAt  int64  `json:"last_at"`
}
type RouteMembers struct {
	Total    int           `json:"total"`
	Items    []RouteMember `json:"items"`
	IDs      []int64       `json:"ids"`
	At       int64         `json:"at"`
	Since    int64         `json:"since"`
	Complete bool          `json:"complete"`
}
type RouteResult struct {
	Revision      string              `json:"revision"`
	Action        string              `json:"action"`
	Committed     bool                `json:"committed"`
	ID            int64               `json:"id"`
	Address       int64               `json:"address"`
	Group         int64               `json:"group"`
	Changed       int                 `json:"changed"`
	Same          int                 `json:"same"`
	Later         int                 `json:"later"`
	Skipped       int                 `json:"skipped"`
	Conflicts     int                 `json:"conflicts"`
	Total         int                 `json:"total"`
	Warnings      []string            `json:"warnings"`
	Blocked       []string            `json:"blocked"`
	Items         []RouteImpact       `json:"items"`
	NodeSets      [][]string          `json:"node_sets,omitempty"`
	DeletedGroups []RouteDeletedGroup `json:"deleted_groups,omitempty"`
}
type RouteImpact struct {
	User    int64    `json:"user"`
	Before  string   `json:"before"`
	After   string   `json:"after"`
	Bucket  string   `json:"bucket"`
	Reason  string   `json:"reason"`
	Nodes   []string `json:"nodes"`
	NodeSet int      `json:"node_set,omitempty"`
}

type routeKey struct{ scope, user int64 }
type routeAssignment struct {
	group, version int64
	defaults       string
}
type routeAccount struct {
	id, planID, createdAt, groupID  int64
	email                           string
	valid, restricted, downloadable bool
	reason                          string
}
type routeSnapshot struct {
	override func(int64) u.RouteOverride
	state    RouteState
	scopes   map[int64]*RouteScope
	groups   map[int64]*RouteGroup
	nodes    map[string]*RouteNode
	links    map[routeKey]routeAssignment
	users    map[int64]routeAccount
	results  map[int64][]u.RouteDecision
}

func sortedRouteKeys[K ~int64 | ~string, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

func routeState(ctx context.Context, tx *sql.Tx) (RouteState, error) {
	var st RouteState
	st.At, st.Snapshot = addressClock()
	err := tx.QueryRowContext(ctx, `SELECT enabled,auto_enabled,epoch,revision,switched_at,insider_version,node_version,promotion_paused,promotion_observation_only FROM v2_entry_routing WHERE id=1`).Scan(&st.Enabled, &st.AutoEnabled, &st.Epoch, &st.Revision, &st.Switched, &st.GlobalVersion, &st.NodeVersion, &st.PromotionPaused, &st.PromotionObservationOnly)
	return st, err
}

func (s *DBService) RoutePlanActive(ctx context.Context) (bool, error) {
	if err := s.ensureNodeAddressSchema(ctx); err != nil {
		return false, err
	}
	return postgres.RoutingActive(ctx, s.db)
}

func (s *DBService) guardLegacyRoute(ctx context.Context) error {
	active, err := s.RoutePlanActive(ctx)
	if err != nil {
		return err
	}
	if active {
		return errors.New(routeRetired)
	}
	return nil
}

func scanRouteRows(ctx context.Context, q dispatchQueryer, stmt string, fn func(*sql.Rows) error, args ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err = fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func routeNodeKey(key string) (string, int64, error) {
	name, raw, ok := strings.Cut(key, "-")
	id, err := strconv.ParseInt(raw, 10, 64)
	if _, found := managedServerDefinitions[name]; !ok || !found || err != nil || id <= 0 || fmt.Sprintf("%s-%d", name, id) != key {
		return "", 0, errors.New("节点编号或协议无效")
	}
	return name, id, nil
}

func routeJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
