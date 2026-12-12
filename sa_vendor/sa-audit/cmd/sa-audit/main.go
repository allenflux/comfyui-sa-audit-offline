// sa-audit 是内容审核服务：文本 / 图片 / 视频进，审核结论出。
//
// 调用方是审核网关（管对外鉴权、外壳、异步任务、回调、留痕、对外版本号），
// 本服务管判定本身：输入解析、检查项归一、图片还原、视频抽帧、提示词、调模型、解析、两路归并。
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit"
	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit/plan"
	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/imagebytes"
	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/server"
	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/urlconvert"
)

func main() {
	if err := run(); err != nil {
		slog.Error("启动失败", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := server.LoadConfig()
	if err != nil {
		return err
	}

	urlconvert.SetLogger(leafLogger{})
	imagebytes.SetLogger(leafLogger{})
	plan.SetEngineLogger(engineLogger{})

	engine := plan.NewXinferenceEngine(plan.XinferenceConfig{
		BaseURL:    cfg.ModelBaseURL,
		Model:      cfg.ModelName,
		APIKey:     cfg.ModelAPIKey,
		MaxRetries: cfg.ModelMaxRetries,
		Timeout:    cfg.ModelTimeout,
	})

	policy := audit.PolicyExplicit
	if cfg.LegacyCheckDefaults {
		policy = audit.PolicyLegacy
	}

	// 图片一律由本服务下载、编成 data URL 送模型：模型是集群内 vLLM，不让它自己出外网拉图。
	converter := urlconvert.NewService(server.DataURLUploader{}).AlwaysDownload()

	svc := audit.NewService(engine, converter, audit.NewSceneExtractor(), audit.ServiceConfig{
		Policy:            policy,
		PromptRole:        plan.PromptRoleSystem,
		DownloadAllImages: true,
	})

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           server.New(cfg.Token, svc, cfg.ModelName).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)

	go func() {
		slog.Info("sa-audit 启动", "listen", cfg.Listen, "model", cfg.ModelName, "model_base_url", cfg.ModelBaseURL)
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}

		return nil
	case <-ctx.Done():
	}

	// 等在途审核跑完再退（k8s 缺省给 30 秒，Deployment 里放宽到审核预算）。
	shutdownCtx, cancel := context.WithTimeout(context.Background(), server.Budget)
	defer cancel()

	return srv.Shutdown(shutdownCtx)
}

// leafLogger 把 urlconvert / imagebytes 的日志转给 slog。
type leafLogger struct{}

func (leafLogger) Infof(format string, args ...any)  { slog.Info(fmt.Sprintf(format, args...)) }
func (leafLogger) Errorf(format string, args ...any) { slog.Error(fmt.Sprintf(format, args...)) }

// engineLogger 把模型引擎的重试日志转给 slog。
type engineLogger struct{}

func (engineLogger) Errorf(ctx context.Context, format string, args ...any) {
	slog.ErrorContext(ctx, fmt.Sprintf(format, args...))
}
