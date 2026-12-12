package server

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit"
)

const (
	// maxBody 是请求体上限。素材都是地址，正文 4 MiB 绰绰有余；对外的上限由审核网关卡。
	maxBody = 4 << 20

	// Budget 是一次审核的总预算（含图片还原、视频抽帧、模型重试）。
	//
	// ⚠️ 比审核网关的 300 秒短 10 秒是刻意的：对外文档写的是「300 秒内某一路超时，仍回 code 0 +
	// error.code=branch_failed」。本服务到点时那一路落成 branch_failed 结论照常回 200；若两边都是 300 秒，
	// 网关会先断开、对外变成 504，结论就丢了。
	Budget = 290 * time.Second
)

// Auditor 是判定层，生产里是 *audit.Service。抽成接口只为测试能换掉。
type Auditor interface {
	Audit(ctx context.Context, req audit.Request) (audit.Result, error)
}

// Server 是 HTTP 入口：鉴权、解析、调判定层、按 view.go 的形状回结果。
type Server struct {
	token   string
	auditor Auditor
	model   string
	budget  time.Duration
}

// New 建一个 Server。model 只进 trace（留痕时知道这次打的是哪个模型）。
func New(token string, auditor Auditor, model string) *Server {
	return &Server{token: token, auditor: auditor, model: model, budget: Budget}
}

// Handler 返回挂好路由的 http.Handler。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /v1/audit", s.audit)

	return mux
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "model": s.model})
}

func (s *Server) audit(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r.Header.Get("Authorization")) {
		writeError(w, http.StatusUnauthorized, "令牌无效")

		return
	}

	var raw map[string]any

	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&raw); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("请求体超过 %d 字节", maxBody))

			return
		}

		writeError(w, http.StatusBadRequest, "请求体需为 JSON 对象："+err.Error())

		return
	}

	req := audit.ParseRequest(raw)
	if req.Text == "" && len(req.Images) == 0 && req.Video == "" {
		writeError(w, http.StatusBadRequest, "text / images / video 至少传一个")

		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.budget)
	defer cancel()

	res, err := s.auditor.Audit(ctx, req)
	if err != nil {
		slog.Error("审核出错（仍有结论则照常返回）", "run_id", res.RunID, "err", err)

		// 有结论（分支失败也会落成一条 error=1 的结论）就照常回；连结论都没有才算接口失败。
		if res.Verdict.Message == "" {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				writeError(w, http.StatusGatewayTimeout, "审核超时")

				return
			}

			writeError(w, http.StatusInternalServerError, "审核执行失败")

			return
		}
	}

	out := fromResult(res, s.model)

	slog.Info("审核完成", "run_id", out.RunID, "scene", out.Stats.Scene, "decision", out.Decision,
		"branch_failed", out.Error != nil, "elapsed_ms", out.Stats.ElapsedMS)

	writeJSON(w, http.StatusOK, out)
}

func (s *Server) authorized(header string) bool {
	got, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return false
	}

	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(s.token)) == 1
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorBody{Error: ErrorView{Code: codeOf(status), Message: message}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("写响应失败", "err", err)
	}
}

// DataURLUploader 把还原后的图片字节直接编成 data URL 交给模型。
//
// 本服务不连对象存储，
// 字节随请求体送给模型（OpenAI 兼容端点都认 data URL），少一个依赖、少一次出站。
type DataURLUploader struct{}

func (DataURLUploader) UploadBytes(_ context.Context, data []byte, mime string) (string, error) {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}
