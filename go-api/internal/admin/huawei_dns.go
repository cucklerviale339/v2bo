package admin

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"

	"forest/go-api/internal/huaweidns"
)

// Huawei's string IDs and multi-value recordsets must not enter the numeric
// DNSPod paths, in particular the automatic DNSPod failover worker.
type HuaweiDNSClient interface {
	Zones(context.Context, huaweidns.Query) (huaweidns.Page[huaweidns.Zone], error)
	Records(context.Context, huaweidns.Query) (huaweidns.Page[huaweidns.Record], error)
	Lines(context.Context, string, string) (huaweidns.Lines, error)
	Save(context.Context, huaweidns.SaveRequest) (huaweidns.Result, error)
	Delete(context.Context, huaweidns.Reference) (huaweidns.Result, error)
	SetStatus(context.Context, huaweidns.StatusRequest) (huaweidns.Result, error)
}

type HuaweiDNSService interface {
	GetHuaweiDNSConfig() (HuaweiDNSStatus, error)
	SaveHuaweiDNSConfig(context.Context, HuaweiDNSConfigRequest) (HuaweiDNSStatus, error)
	TestHuaweiDNSConfig(context.Context, HuaweiDNSConfigRequest) error
	HuaweiDNS() (HuaweiDNSClient, error)
}

var _ HuaweiDNSService = (*DBService)(nil)

const (
	huaweiAKKey  = "huawei_ak"
	huaweiSKKey  = "huawei_sk"
	huaweiTTLKey = "huawei_ddns_ttl"
)

type HuaweiDNSConfigRequest struct {
	AK    string `json:"ak"`
	SK    string `json:"sk"`
	TTL   *int64 `json:"ddns_ttl"`
	Clear bool   `json:"clear"`
}

type HuaweiDNSStatus struct {
	Configured bool   `json:"configured"`
	Masked     string `json:"credential_masked,omitempty"`
	Source     string `json:"source,omitempty"`
	TTL        int64  `json:"ddns_ttl"`
	TTLEnv     bool   `json:"ttl_env"`
	Problem    string `json:"problem,omitempty"`
}

type huaweiConfig struct {
	ak, sk      string
	ttl         int64
	env, ttlEnv bool
}

func readHuaweiConfig(cfg *phpConfigFile) huaweiConfig {
	c := huaweiConfig{ak: strings.TrimSpace(cfg.stringValue(huaweiAKKey, "")), sk: strings.TrimSpace(cfg.stringValue(huaweiSKKey, ""))}
	ak, sk := strings.TrimSpace(os.Getenv("HUAWEI_AK")), strings.TrimSpace(os.Getenv("HUAWEI_SK"))
	// Do not pair a key supplied by the process with a different account's SK.
	if ak != "" || sk != "" {
		c.ak, c.sk, c.env = ak, sk, true
	}
	ttl := strings.TrimSpace(os.Getenv("DDNS_TTL"))
	c.ttlEnv = ttl != ""
	if !c.ttlEnv {
		ttl = cfg.stringValue(huaweiTTLKey, strconv.Itoa(huaweidns.DefaultTTL))
	}
	c.ttl, _ = strconv.ParseInt(ttl, 10, 64)
	return c
}

func loadHuaweiConfig() (huaweiConfig, error) {
	cfg, err := loadAdminConfigStore(adminConfigPath())
	if err != nil {
		return huaweiConfig{}, errors.New("读取华为云 DNS 账号配置失败")
	}
	return readHuaweiConfig(cfg), nil
}

func (c huaweiConfig) check() error {
	if c.ttl < 1 || c.ttl > huaweidns.MaxTTL {
		return errors.New("DDNS_TTL 必须为 1 到 2147483647 之间的整数秒")
	}
	if c.ak == "" || c.sk == "" || strings.ContainsAny(c.ak+c.sk, " \r\t\n") || len(c.ak) > 256 || len(c.sk) > 1024 {
		if c.env {
			return errors.New("请在服务器环境变量中同时正确设置 HUAWEI_AK 和 HUAWEI_SK")
		}
		return errors.New("请同时填写华为云 AK 和 SK")
	}
	return nil
}

func (c huaweiConfig) status() HuaweiDNSStatus {
	status := HuaweiDNSStatus{TTL: c.ttl, TTLEnv: c.ttlEnv}
	if c.env {
		status.Source = "env"
	} else if c.ak != "" || c.sk != "" {
		status.Source = "config"
	}
	if err := c.check(); err != nil {
		if status.Source != "" || c.ttl < 1 || c.ttl > huaweidns.MaxTTL {
			status.Problem = err.Error()
		}
		return status
	}
	status.Configured = true
	status.Masked = "****"
	if len(c.ak) > 8 {
		status.Masked += c.ak[len(c.ak)-4:]
	}
	return status
}

func (s *DBService) GetHuaweiDNSConfig() (HuaweiDNSStatus, error) {
	cfg, err := loadHuaweiConfig()
	if err != nil {
		return HuaweiDNSStatus{}, err
	}
	return cfg.status(), nil
}

func (s *DBService) huaweiClient(c huaweiConfig) HuaweiDNSClient {
	if s.huaweiDNSClientFactory != nil {
		return s.huaweiDNSClientFactory(c.ak, c.sk, c.ttl)
	}
	return huaweidns.New(c.ak, c.sk, c.ttl)
}

func (s *DBService) HuaweiDNS() (HuaweiDNSClient, error) {
	cfg, err := loadHuaweiConfig()
	if err != nil {
		return nil, err
	}
	if err = cfg.check(); err != nil {
		return nil, err
	}
	return s.huaweiClient(cfg), nil
}

func (c huaweiConfig) applying(req HuaweiDNSConfigRequest) (huaweiConfig, error) {
	ak, sk := strings.TrimSpace(req.AK), strings.TrimSpace(req.SK)
	if ak != "" || sk != "" {
		if c.env {
			return c, errors.New("华为云凭证由服务器环境变量管理")
		}
		c.ak, c.sk = ak, sk
	}
	if req.TTL != nil {
		if c.ttlEnv && c.ttl != *req.TTL {
			return c, errors.New("默认 TTL 由服务器环境变量 DDNS_TTL 管理")
		}
		c.ttl = *req.TTL
	}
	return c, c.check()
}

func (s *DBService) verifyHuawei(ctx context.Context, c huaweiConfig) error {
	_, err := s.huaweiClient(c).Zones(ctx, huaweidns.Query{Current: 1, PageSize: 1})
	return err
}

func (s *DBService) TestHuaweiDNSConfig(ctx context.Context, req HuaweiDNSConfigRequest) error {
	if req.Clear {
		return errors.New("测试连接不接受清除参数")
	}
	c, err := loadHuaweiConfig()
	if err != nil {
		return err
	}
	c, err = c.applying(req)
	if err != nil {
		return err
	}
	return s.verifyHuawei(ctx, c)
}

func (s *DBService) SaveHuaweiDNSConfig(ctx context.Context, req HuaweiDNSConfigRequest) (HuaweiDNSStatus, error) {
	old, err := loadHuaweiConfig()
	if err != nil {
		return HuaweiDNSStatus{}, err
	}
	next := old
	if req.Clear {
		if old.env || req.AK != "" || req.SK != "" || req.TTL != nil {
			return HuaweiDNSStatus{}, errors.New("无法清除环境凭证或同时提交新配置")
		}
	} else {
		next, err = old.applying(req)
		if err != nil {
			return HuaweiDNSStatus{}, err
		}
		// Never hold the shared configuration mutex across a cloud request.
		if next.ak != old.ak || next.sk != old.sk {
			if err = s.verifyHuawei(ctx, next); err != nil {
				return HuaweiDNSStatus{}, err
			}
		}
	}
	if err = ctx.Err(); err != nil {
		return HuaweiDNSStatus{}, err
	}
	err = updateAdminConfigStore(adminConfigPath(), func(cfg *phpConfigFile) error {
		if readHuaweiConfig(cfg) != old {
			return huaweidns.ErrChanged
		}
		if req.Clear {
			keys := []string{huaweiAKKey, huaweiSKKey, huaweiTTLKey}
			for _, key := range keys {
				delete(cfg.values, key)
			}
			cfg.order = removeConfigKeys(cfg.order, keys...)
			return nil
		}
		if !next.env {
			cfg.values[huaweiAKKey] = phpConfigValue{kind: phpConfigScalar, scalar: next.ak}
			cfg.values[huaweiSKKey] = phpConfigValue{kind: phpConfigScalar, scalar: next.sk}
		}
		if !next.ttlEnv {
			cfg.values[huaweiTTLKey] = phpConfigValue{kind: phpConfigScalar, scalar: strconv.FormatInt(next.ttl, 10)}
		}
		return nil
	})
	if errors.Is(err, huaweidns.ErrChanged) {
		return HuaweiDNSStatus{}, errors.New("华为云账号设置已变更，请刷新后再保存")
	}
	if err != nil {
		return HuaweiDNSStatus{}, errors.New("保存华为云 DNS 配置失败")
	}
	return s.GetHuaweiDNSConfig()
}
