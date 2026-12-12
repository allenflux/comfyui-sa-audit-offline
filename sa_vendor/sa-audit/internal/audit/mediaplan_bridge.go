package audit

import (
	"context"

	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/audit/plan"
	"github.com/allenflux/comfyui-sa-audit-offline/sa-audit/internal/frames"
)

// 本文件把线上的生产依赖（urlconvert.Result 的 ImageConverter、带 SceneOptions 的
// VideoExtractor）适配成 plan 的注入接口。
//
// plan 的媒体接口刻意不引用 urlconvert.Result / frames.SceneOptions 具体类型
// （否则叶子包就把 imagebytes/frames 之类拖回来了）。SceneOptions 用装配时的
// s.cfg.SceneOptions（生产为零值，由 frames.withDefaults 兜成生效值）。

// planImageConverter 把线上 ImageConverter（返回 urlconvert.Result）适配成 plan.ImageConverter。
// 只透传 Status/URL，Bytes 留空。
type planImageConverter struct{ inner ImageConverter }

func (a planImageConverter) ConvertBatch(ctx context.Context, urls []string) []plan.ConvertResult {
	rs := a.inner.ConvertBatch(ctx, urls)

	out := make([]plan.ConvertResult, len(rs))
	for i, r := range rs {
		out[i] = plan.ConvertResult{Status: r.Status, URL: r.URL}
	}

	return out
}

// planVideoExtractor 把线上 VideoExtractor（带 SceneOptions）适配成 plan.VideoExtractor。
// SceneOptions 固定取装配值——与 runVideo 直接调 s.extractor 时用的同一份，抽出的帧一致。
type planVideoExtractor struct {
	inner VideoExtractor
	opt   frames.SceneOptions
}

func (a planVideoExtractor) ExtractScenes(ctx context.Context, src string) ([][]byte, error) {
	return a.inner.ExtractScenes(ctx, src, a.opt)
}

// imagePlanDeps 是图文路解析用的线上依赖：Passthrough 为 nil（带后缀图直发 URL）、
// Strict=false（部分还原失败照走，与旧版一致）。converter 为 nil 时 Converter 也为 nil，
// 无后缀图会以「未配置还原能力」执行错误回绝，与旧 prepareImages 一致。
func (s *Service) imagePlanDeps() plan.Deps {
	d := plan.Deps{Strict: false, ConvertAll: s.cfg.DownloadAllImages}
	if s.converter != nil {
		d.Converter = planImageConverter{s.converter}
	}

	return d
}
