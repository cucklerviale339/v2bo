package huaweidns

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

type Reference struct {
	ZoneID  string `json:"domain_id"`
	Domain  string `json:"domain"`
	ID      string `json:"record_id"`
	Version string `json:"version"`
}

type SaveRequest struct {
	Reference
	Name    string   `json:"sub_domain"`
	Type    string   `json:"record_type"`
	Line    string   `json:"record_line_id"`
	Records []string `json:"records"`
	TTL     *int64   `json:"ttl"`
	Weight  *int64   `json:"weight"`
}

type StatusRequest struct {
	Reference
	Status string `json:"status"`
}

type Result struct {
	ID     string `json:"record_id"`
	Status string `json:"status"`
}

type recordBody struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	TTL     int64    `json:"ttl"`
	Line    string   `json:"line,omitempty"`
	Records []string `json:"records"`
	Weight  *int64   `json:"weight,omitempty"`
}

var (
	labelPattern = regexp.MustCompile(`^[a-z0-9_][a-z0-9_-]{0,62}$`)
	linePattern  = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
)

func fqdn(hostname, domain string) (string, error) {
	bad := errors.New("主机记录无效，请填写 @、* 或当前域名下的主机名")
	raw := strings.TrimSpace(hostname)
	if raw == "" {
		return "", bad
	}
	name := domainName(raw)
	if name == "@" {
		name = domain
	} else if name != domain && !strings.HasSuffix(name, "."+domain) {
		if strings.HasSuffix(raw, ".") {
			return "", bad
		}
		name += "." + domain
	}
	ascii, err := idna.ToASCII(name)
	if err != nil || len(ascii) > 253 {
		return "", bad
	}
	for i, label := range strings.Split(ascii, ".") {
		if i == 0 && label == "*" {
			continue
		}
		if !labelPattern.MatchString(label) || strings.HasSuffix(label, "-") {
			return "", bad
		}
	}
	return name + ".", nil
}

func values(kind string, values []string) ([]string, error) {
	if len(values) == 0 || (kind == "CNAME" && len(values) != 1) {
		return nil, errors.New("请填写记录值，CNAME 仅支持单个目标")
	}
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v == "" || strings.ContainsAny(raw, "\r\n\x00") {
			return nil, errors.New("每行填写一个非空记录值")
		}
		switch kind {
		case "A", "AAAA":
			ip, err := netip.ParseAddr(v)
			if err != nil || ip.Zone() != "" || ip.Is4() != (kind == "A") {
				return nil, errors.New("记录值与 IP 地址类型不符")
			}
		case "CNAME", "NS":
			if strings.ContainsAny(v, " \t") || v == "." {
				return nil, errors.New("请填写有效的目标域名")
			}
			v = strings.TrimSuffix(v, ".") + "."
		case "MX":
			fields := strings.Fields(v)
			if len(fields) != 2 {
				return nil, errors.New("MX 格式为优先级和邮件服务器，每行一条")
			}
			if _, err := strconv.ParseUint(fields[0], 10, 16); err != nil {
				return nil, errors.New("MX 优先级应在 0 到 65535 之间")
			}
			v = fields[0] + " " + strings.TrimSuffix(fields[1], ".") + "."
		case "TXT":
			if !strings.HasPrefix(v, "\"") && !strings.HasSuffix(v, "\"") {
				v = "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(v) + "\""
			} else if len(v) < 2 || !strings.HasPrefix(v, "\"") || !strings.HasSuffix(v, "\"") {
				return nil, errors.New("请核对 TXT 记录的双引号")
			}
		}
		if seen[v] {
			return nil, errors.New("同一记录集不能包含重复记录值")
		}
		seen[v] = true
		out = append(out, v)
	}
	return out, nil
}

func (ref Reference) path() string {
	return "/v2.1/zones/" + ref.ZoneID + "/recordsets/" + ref.ID
}

// Re-read both resources with GET before writing. In particular the Huawei
// status endpoint only takes a recordset ID, not the zone selected in the UI.
func (c *Client) current(ctx context.Context, ref Reference) (Record, error) {
	if !resourceID.MatchString(ref.ID) || ref.Version == "" {
		return Record{}, errors.New("缺少记录 ID 或版本，请刷新")
	}
	z, err := c.zone(ctx, ref.ZoneID, ref.Domain)
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err = c.call(ctx, http.MethodGet, ref.path(), nil, nil, &r); err != nil {
		return Record{}, err
	}
	if err = r.normalize(z); err != nil {
		return Record{}, err
	}
	if r.ID != ref.ID || r.Version != ref.Version {
		return Record{}, ErrChanged
	}
	if r.ReadOnly != "" {
		return Record{}, errors.New("无法修改该记录：" + r.ReadOnly)
	}
	return r, nil
}

func (c *Client) write(ctx context.Context, method, path, id string, body any) (Result, error) {
	var resp struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := c.call(ctx, method, path, nil, body, &resp); err != nil {
		return Result{}, err
	}
	if !resourceID.MatchString(resp.ID) || (id != "" && resp.ID != id) || resp.Status == "" || resp.Status == "ERROR" {
		return Result{}, ErrUnknown
	}
	return Result{ID: resp.ID, Status: resp.Status}, nil
}

func (c *Client) Save(ctx context.Context, req SaveRequest) (Result, error) {
	if !resourceID.MatchString(req.ZoneID) || domainName(req.Domain) == "" {
		return Result{}, errors.New("请选择有效公网域名")
	}
	kind := strings.ToUpper(strings.TrimSpace(req.Type))
	if !slices.Contains(recordTypes, kind) {
		return Result{}, errors.New("不支持该记录类型")
	}
	name, err := fqdn(req.Name, domainName(req.Domain))
	if err != nil {
		return Result{}, err
	}
	if kind == "NS" && domainName(name) == domainName(req.Domain) {
		return Result{}, errors.New("根域名的 NS 由系统管理")
	}
	if req.Weight != nil && (*req.Weight < 0 || *req.Weight > 1000) {
		return Result{}, errors.New("权重应在 0 到 1000 之间")
	}
	if req.TTL != nil && (*req.TTL < 1 || *req.TTL > MaxTTL) {
		return Result{}, errors.New("TTL 应在 1 到 2147483647 秒之间")
	}
	records, err := values(kind, req.Records)
	if err != nil {
		return Result{}, err
	}
	body := recordBody{Name: name, Type: kind, Weight: req.Weight, Records: records, TTL: c.ttl}
	if req.TTL != nil {
		body.TTL = *req.TTL
	}
	if req.ID != "" {
		r, err := c.current(ctx, req.Reference)
		if err != nil {
			return Result{}, err
		}
		if req.Line != "" && req.Line != r.Line {
			return Result{}, errors.New("华为云不支持原地更换记录线路，请新建记录")
		}
		// Huawei's PUT schema does not accept line. Omitted weight, tags and
		// description retain their current values. Never apply DDNS_TTL on edits.
		if req.TTL == nil {
			body.TTL = r.TTL
		}
		if body.TTL < 1 || body.TTL > MaxTTL {
			return Result{}, errors.New("请填写有效 TTL")
		}
		return c.write(ctx, http.MethodPut, req.path(), req.ID, body)
	}
	if req.Version != "" {
		return Result{}, ErrChanged
	}
	if body.TTL < 1 || body.TTL > MaxTTL {
		return Result{}, errors.New("请核对默认 TTL 配置")
	}
	body.Line = strings.TrimSpace(req.Line)
	if body.Line == "" {
		body.Line = "default_view"
	}
	if !linePattern.MatchString(body.Line) {
		return Result{}, errors.New("线路 ID 无效")
	}
	z, err := c.zone(ctx, req.ZoneID, req.Domain)
	if err != nil {
		return Result{}, err
	}
	if z.Status != "ACTIVE" {
		return Result{}, errors.New("当前域名状态不允许添加记录")
	}
	return c.write(ctx, http.MethodPost, "/v2.1/zones/"+z.ID+"/recordsets", "", body)
}

func (c *Client) Delete(ctx context.Context, ref Reference) (Result, error) {
	if _, err := c.current(ctx, ref); err != nil {
		return Result{}, err
	}
	return c.write(ctx, http.MethodDelete, ref.path(), ref.ID, nil)
}

func (c *Client) SetStatus(ctx context.Context, req StatusRequest) (Result, error) {
	if req.Status != "ENABLE" && req.Status != "DISABLE" {
		return Result{}, errors.New("记录状态无效")
	}
	r, err := c.current(ctx, req.Reference)
	if err != nil {
		return Result{}, err
	}
	if (r.Status == "DISABLE") == (req.Status == "DISABLE") {
		return Result{ID: r.ID, Status: r.Status}, nil
	}
	return c.write(ctx, http.MethodPut, "/v2.1/recordsets/"+r.ID+"/statuses/set", r.ID, map[string]string{"status": req.Status})
}
