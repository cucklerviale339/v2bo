// Package huaweidns manages public DNS zones through Huawei Cloud's international
// Hong Kong endpoint. Zone and recordset identifiers are opaque strings.
package huaweidns

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	host        = "dns.ap-southeast-1.myhuaweicloud.com"
	DefaultTTL  = 10
	MaxTTL      = 2147483647
	maxResponse = 8 << 20
)

type Client struct {
	ak, sk string
	ttl    int64
	http   *http.Client
}

func New(ak, sk string, ttl int64) *Client {
	return &Client{ak: strings.TrimSpace(ak), sk: strings.TrimSpace(sk), ttl: ttl,
		http: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

// All paths are built from literal API segments and validated resource IDs.
// The signature includes the trailing slash even when the request URL does not.
func (c *Client) sign(req *http.Request, body []byte, at time.Time) {
	const algorithm = "SDK-HMAC-SHA256"
	const signed = "host;x-sdk-date"
	date := at.UTC().Format("20060102T150405Z")
	canonical := strings.Join([]string{
		req.Method, strings.TrimSuffix(req.URL.EscapedPath(), "/") + "/", req.URL.RawQuery,
		"host:" + req.URL.Host + "\nx-sdk-date:" + date + "\n", signed, fmt.Sprintf("%x", sha256.Sum256(body)),
	}, "\n")
	mac := hmac.New(sha256.New, []byte(c.sk))
	fmt.Fprintf(mac, "%s\n%s\n%x", algorithm, date, sha256.Sum256([]byte(canonical)))
	req.Header.Set("X-Sdk-Date", date)
	req.Header.Set("Authorization", algorithm+" Access="+c.ak+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(mac.Sum(nil)))
}

var codePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{1,18}[.][A-Za-z0-9_-]{1,32}$`)

// Never surface provider error text, request headers, URLs or raw network errors.
// An API gateway can echo signed headers, submitted records and account data.
func (c *Client) apiError(status int, data []byte) error {
	var payload struct {
		Code      string `json:"code"`
		ErrorCode string `json:"error_code"`
	}
	_ = json.Unmarshal(data, &payload)
	code := payload.Code
	if code == "" {
		code = payload.ErrorCode
	}
	detail := fmt.Sprintf("HTTP %d", status)
	if codePattern.MatchString(code) && !strings.Contains(code, c.ak) && !strings.Contains(code, c.sk) {
		detail += " · " + code
	}
	msg := "华为云 DNS 请求失败"
	switch status {
	case 400, 422:
		msg = "华为云拒绝了请求，请核对域名、线路、TTL 和记录值格式"
	case 401:
		msg = "华为云鉴权失败，请核对 AK、SK 和服务器时钟"
	case 403:
		msg = "华为云拒绝访问，请核对凭证及 IAM 的公网 DNS 权限"
	case 404:
		msg = "华为云未找到该资源，请刷新后重试"
	case 409:
		msg = "华为云记录冲突，请刷新并检查同名、同类型和同线路的记录集"
	case 429:
		msg = "华为云请求频率过高，请稍后重试"
	}
	return fmt.Errorf("%s（%s）", msg, detail)
}

var ErrUnknown = errors.New("华为云未能确认写入结果，请先刷新记录并核对，避免重复操作")

func (c *Client) call(ctx context.Context, method, path string, params url.Values, payload, out any) error {
	if c == nil || c.ak == "" || c.sk == "" {
		return errors.New("请先配置华为云国际版 AK 和 SK")
	}
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return errors.New("华为云 DNS 参数格式无效")
		}
	}
	// Query names are fixed ASCII literals, each with exactly one value.
	u := url.URL{Scheme: "https", Host: host, Path: path, RawQuery: strings.ReplaceAll(params.Encode(), "+", "%20")}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return errors.New("华为云 DNS 请求地址无效")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	c.sign(req, body, time.Now())
	write := method != http.MethodGet
	resp, err := c.http.Do(req)
	if err != nil {
		if write {
			return ErrUnknown
		}
		return errors.New("无法连接华为云国际版 DNS，请检查网络或稍后重试")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse || (write && (resp.StatusCode >= 500 || resp.StatusCode == 408)) {
		if write {
			return ErrUnknown
		}
		return errors.New("读取华为云 DNS 响应失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return c.apiError(resp.StatusCode, data)
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		if write {
			return ErrUnknown
		}
		return errors.New("华为云 DNS 响应格式无效")
	}
	return nil
}
