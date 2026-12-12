package server

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit/plan"
)

// Config 是服务的全部配置，只从环境变量读（k8s Deployment 里写）。
//
// 本服务自己决定调哪个模型：换模型改部署里的 AUDIT_MODEL_*，调用方不用动。
type Config struct {
	// Listen 是监听地址，缺省 :50030。
	Listen string

	// Token 是调用方（审核网关）带的 Bearer 令牌。必填：空着就拒绝启动，
	// 免得一个不鉴权的审核服务被挂到能出网的节点上。
	Token string

	// ModelBaseURL / ModelName / ModelAPIKey 是审核模型（OpenAI 兼容端点）。
	ModelBaseURL string
	ModelName    string
	ModelAPIKey  string

	ModelTimeout    time.Duration
	ModelMaxRetries int

	// LegacyCheckDefaults 打开后没传的检查项按旧版的「四项默认开」处理，
	// 只给一致率对照用，平时恒为 false。见 plan/checks.go。
	LegacyCheckDefaults bool
}

// LoadConfig 读环境变量并校验。
func LoadConfig() (Config, error) {
	c := Config{
		Listen:       envOr("AUDIT_LISTEN", ":50030"),
		Token:        strings.TrimSpace(os.Getenv("AUDIT_API_TOKEN")),
		ModelBaseURL: strings.TrimRight(strings.TrimSpace(os.Getenv("AUDIT_MODEL_BASE_URL")), "/"),
		ModelName:    envOr("AUDIT_MODEL_NAME", plan.DefaultModel),
		ModelAPIKey:  strings.TrimSpace(os.Getenv("AUDIT_MODEL_API_KEY")),
	}

	if c.Token == "" {
		return c, fmt.Errorf("AUDIT_API_TOKEN 未设置")
	}

	if c.ModelBaseURL == "" {
		return c, fmt.Errorf("AUDIT_MODEL_BASE_URL 未设置")
	}

	secs, err := envInt("AUDIT_MODEL_TIMEOUT_SECONDS", int(plan.DefaultTimeout/time.Second), 5, 600)
	if err != nil {
		return c, err
	}

	c.ModelTimeout = time.Duration(secs) * time.Second

	if c.ModelMaxRetries, err = envInt("AUDIT_MODEL_MAX_RETRIES", plan.DefaultMaxRetries, 0, 10); err != nil {
		return c, err
	}

	if v := strings.TrimSpace(os.Getenv("AUDIT_LEGACY_CHECK_DEFAULTS")); v != "" {
		if c.LegacyCheckDefaults, err = strconv.ParseBool(v); err != nil {
			return c, fmt.Errorf("AUDIT_LEGACY_CHECK_DEFAULTS 不是布尔值：%q", v)
		}
	}

	return c, nil
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}

	return def
}

func envInt(key string, def, lo, hi int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}

	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s 要是 %d–%d 的整数，得 %q", key, lo, hi, v)
	}

	return n, nil
}
