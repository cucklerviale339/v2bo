package huaweidns

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	resourceID  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)
	recordTypes = []string{"A", "AAAA", "CNAME", "TXT", "MX", "SRV", "CAA", "NS"}
	errResponse = errors.New("华为云返回了不完整或不匹配的 DNS 数据，请刷新后核对")
	ErrChanged  = errors.New("域名或记录已经变化，请刷新列表后重新核对")
)

type Zone struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ZoneType    string `json:"zone_type"`
	Status      string `json:"status"`
	Count       int64  `json:"record_num"`
	UpdatedAt   string `json:"updated_at"`
	Description string `json:"description"`
}

type AliasTarget struct {
	Type   string `json:"resource_type"`
	Domain string `json:"resource_domain_name"`
}

type Record struct {
	ID          string       `json:"id"`
	ZoneID      string       `json:"zone_id"`
	ZoneName    string       `json:"zone_name"`
	Name        string       `json:"name"`
	Type        string       `json:"type"`
	Line        string       `json:"line"`
	TTL         int64        `json:"ttl"`
	Weight      *int64       `json:"weight"`
	Records     []string     `json:"records"`
	Status      string       `json:"status"`
	UpdatedAt   string       `json:"updated_at"`
	Default     bool         `json:"default"`
	Alias       *AliasTarget `json:"alias_target,omitempty"`
	HealthCheck string       `json:"health_check_id,omitempty"`
	Description string       `json:"description"`
	Version     string       `json:"version,omitempty"`
	ReadOnly    string       `json:"read_only,omitempty"`
}

type metadata struct {
	Total *int64 `json:"total_count"`
}

type Query struct {
	ZoneID, Domain, Keyword, Type, SearchBy string
	Current, PageSize                       int64
}

func (q Query) params() (url.Values, error) {
	if q.Current < 1 || q.PageSize < 1 || q.PageSize > 100 || q.Current-1 > 2147483647/q.PageSize || len(q.Keyword) > 512 {
		return nil, errors.New("请检查分页参数和搜索内容")
	}
	// Huawei can return recordsets in ID order when either sort parameter is omitted.
	return url.Values{
		"limit":    {strconv.FormatInt(q.PageSize, 10)},
		"offset":   {strconv.FormatInt((q.Current-1)*q.PageSize, 10)},
		"sort_key": {"created_at"},
		"sort_dir": {"desc"},
	}, nil
}

type Page[T any] struct {
	Data  []T   `json:"data"`
	Total int64 `json:"total"`
}

func page[T any](data []T, meta metadata) (Page[T], error) {
	if meta.Total == nil || *meta.Total < int64(len(data)) {
		return Page[T]{}, errResponse
	}
	if data == nil {
		data = []T{}
	}
	return Page[T]{Data: data, Total: *meta.Total}, nil
}

func domainName(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

func (c *Client) Zones(ctx context.Context, q Query) (Page[Zone], error) {
	params, err := q.params()
	if err != nil {
		return Page[Zone]{}, err
	}
	params.Set("type", "public")
	if keyword := strings.TrimSpace(q.Keyword); keyword != "" {
		params.Set("name", keyword)
	}
	var res struct {
		Zones    []Zone   `json:"zones"`
		Metadata metadata `json:"metadata"`
	}
	if err = c.call(ctx, http.MethodGet, "/v2/zones", params, nil, &res); err != nil {
		return Page[Zone]{}, err
	}
	for i := range res.Zones {
		z := &res.Zones[i]
		z.Name = domainName(z.Name)
		if z.ZoneType != "public" || z.Name == "" || !resourceID.MatchString(z.ID) {
			return Page[Zone]{}, errResponse
		}
	}
	return page(res.Zones, res.Metadata)
}

func (c *Client) zone(ctx context.Context, id, domain string) (Zone, error) {
	if !resourceID.MatchString(id) || domainName(domain) == "" {
		return Zone{}, errors.New("请先选择华为云公网域名")
	}
	var z Zone
	if err := c.call(ctx, http.MethodGet, "/v2/zones/"+id, nil, nil, &z); err != nil {
		return Zone{}, err
	}
	z.Name = domainName(z.Name)
	if z.ID != id || z.ZoneType != "public" || z.Name != domainName(domain) {
		return Zone{}, ErrChanged
	}
	return z, nil
}

func (r *Record) normalize(z Zone) error {
	name := domainName(r.Name)
	if !resourceID.MatchString(r.ID) || r.ZoneID != z.ID || domainName(r.ZoneName) != z.Name ||
		(name != z.Name && !strings.HasSuffix(name, "."+z.Name)) || r.Type == "" || r.Status == "" {
		return errResponse
	}
	r.ZoneName = z.Name
	r.Name = strings.TrimSuffix(name, "."+z.Name)
	if name == z.Name {
		r.Name = "@"
	} else if r.Name == z.Name || strings.HasSuffix(r.Name, "."+z.Name) {
		// The editor also accepts full names. An ambiguous relative name
		// must round-trip as an explicit FQDN, never as a shorter host.
		r.Name = name + "."
	}
	if r.Line == "" {
		r.Line = "default_view"
	}
	switch {
	case r.Default || r.Type == "SOA" || (r.Type == "NS" && r.Name == "@"):
		r.ReadOnly = "系统记录"
	case r.Alias != nil:
		r.ReadOnly = "别名记录"
	case r.HealthCheck != "":
		r.ReadOnly = "已绑定健康检查"
	case !slices.Contains(recordTypes, r.Type):
		r.ReadOnly = "特殊记录"
	case r.Status != "ACTIVE" && r.Status != "DISABLE" && r.Status != "ENABLE":
		r.ReadOnly = "请等待记录恢复稳定"
	case z.Status != "ACTIVE":
		r.ReadOnly = "域名当前不可修改"
	}
	// Ignore any revision hints supplied by a remote payload. The same projection
	// is used for the list and the authoritative re-read before a mutation.
	r.Version = ""
	canonical := *r
	canonical.Records = slices.Clone(r.Records)
	slices.Sort(canonical.Records)
	b, _ := json.Marshal(canonical)
	r.Version = fmt.Sprintf("%x", sha256.Sum256(b))
	return nil
}

func (c *Client) Records(ctx context.Context, q Query) (Page[Record], error) {
	params, err := q.params()
	if err != nil {
		return Page[Record]{}, err
	}
	kind := strings.ToUpper(strings.TrimSpace(q.Type))
	if kind != "" {
		if !slices.Contains(recordTypes, kind) && kind != "SOA" {
			return Page[Record]{}, errors.New("不支持该记录类型")
		}
		params.Set("type", kind)
	}
	if q.SearchBy != "" && q.SearchBy != "name" && q.SearchBy != "value" {
		return Page[Record]{}, errors.New("未知搜索方式")
	}
	z, err := c.zone(ctx, q.ZoneID, q.Domain)
	if err != nil {
		return Page[Record]{}, err
	}
	path := "/v2.1/zones/" + z.ID + "/recordsets"
	if keyword := strings.TrimSpace(q.Keyword); keyword != "" {
		if q.SearchBy == "value" {
			// Only the account-level endpoint offers a records filter. Keep the
			// request scoped and verify the zone on every returned recordset.
			path = "/v2.1/recordsets"
			params.Set("zone_type", "public")
			params.Set("zone_id", z.ID)
			params.Set("records", keyword)
		} else {
			if keyword == "@" {
				keyword = z.Name + "."
				params.Set("search_mode", "equal")
			}
			params.Set("name", keyword)
		}
	}
	var res struct {
		Records  []Record `json:"recordsets"`
		Metadata metadata `json:"metadata"`
	}
	if err = c.call(ctx, http.MethodGet, path, params, nil, &res); err != nil {
		return Page[Record]{}, err
	}
	for i := range res.Records {
		if err = res.Records[i].normalize(z); err != nil {
			return Page[Record]{}, err
		}
	}
	return page(res.Records, res.Metadata)
}
