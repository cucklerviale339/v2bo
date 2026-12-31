package huaweidns

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type Line struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Parent string `json:"father_id,omitempty"`
	Source string `json:"source,omitempty"`
}

type Lines struct {
	Data        []Line   `json:"data"`
	Unavailable []string `json:"unavailable,omitempty"`
}

type remoteLine struct {
	Line
	ZoneLine string `json:"line"`
	ZoneName string `json:"line_name"`
	LineID   string `json:"line_id"`
	Status   string `json:"status"`
}

// Huawei separates system lines, lines in use, custom lines and line groups.
// A limited IAM account may only have permission for some of these catalogs.
func (c *Client) Lines(ctx context.Context, id, domain string) (Lines, error) {
	z, err := c.zone(ctx, id, domain)
	if err != nil {
		return Lines{}, err
	}
	out := Lines{Data: []Line{{ID: "default_view", Name: "默认"}}}
	seen := map[string]int{"default_view": 0}
	for _, source := range []struct{ path, label, kind string }{
		{"/v2.1/zones/" + z.ID + "/lines", "域名线路", "zone"},
		{"/v2.1/system-lines", "系统线路", "system"},
		{"/v2.1/customlines", "自定义线路", "custom"},
		{"/v2.1/linegroups", "线路组", "group"},
	} {
		for offset := 0; ; {
			params := url.Values{"limit": {"500"}, "offset": {strconv.Itoa(offset)}}
			if source.path == "/v2.1/system-lines" {
				params.Set("locale", "zh-cn")
			}
			// Summary mode omits customer IP ranges. Detail mode caps pages at 100.
			if source.path == "/v2.1/customlines" {
				params.Set("show_detail", "false")
			}
			var res struct {
				Lines    []remoteLine `json:"lines"`
				Groups   []remoteLine `json:"linegroups"`
				Metadata metadata     `json:"metadata"`
			}
			if offset >= 10000 || c.call(ctx, http.MethodGet, source.path, params, nil, &res) != nil {
				out.Unavailable = append(out.Unavailable, source.label)
				break
			}
			items := append(res.Lines, res.Groups...)
			for _, item := range items {
				line := item.Line
				if item.ZoneLine != "" {
					line.ID = item.ZoneLine
					line.Name = item.ZoneName
				}
				if item.LineID != "" {
					line.ID = item.LineID
				}
				if line.ID == "" || (item.Status != "" && item.Status != "ACTIVE") {
					continue
				}
				line.Source = source.kind
				// The zone inventory may already contain a system line without
				// its ISP/REGION ancestry. Keep the position but enrich it from
				// the owning catalog, including when the parent arrives later.
				if i, ok := seen[line.ID]; ok {
					old := &out.Data[i]
					if old.Source == "zone" && line.Source != "zone" {
						old.Source = line.Source
						if line.Parent != "" {
							old.Parent = line.Parent
						}
						if strings.TrimSpace(line.Name) != "" {
							old.Name = line.Name
						}
					}
					continue
				}
				if strings.TrimSpace(line.Name) == "" {
					line.Name = line.ID
				}
				seen[line.ID] = len(out.Data)
				out.Data = append(out.Data, line)
			}
			offset += len(items)
			if len(items) == 0 || res.Metadata.Total == nil || int64(offset) >= *res.Metadata.Total {
				break
			}
		}
	}
	return out, nil
}
