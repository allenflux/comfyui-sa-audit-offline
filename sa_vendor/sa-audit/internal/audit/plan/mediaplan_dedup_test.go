package plan

import (
	"context"
	"testing"
)

// recordingConverter 把每个无后缀 URL 还原成 <u>.jpg（.jpg 好让 MergeImageLists 留下它），
// 并记录实际收到的 urls。
//
//	dedupe=true  复刻线上 urlconvert.Service.ConvertBatch：内部先去重，返回条数可能少于入参。
//	dedupe=false 逐条处理、不去重。
type recordingConverter struct {
	dedupe bool
	got    []string
}

func (c *recordingConverter) ConvertBatch(_ context.Context, urls []string) []ConvertResult {
	in := urls
	if c.dedupe {
		in = dedupImageURLs(urls)
	}

	c.got = append([]string(nil), in...)

	out := make([]ConvertResult, len(in))
	for i, u := range in {
		out[i] = ConvertResult{Status: "ok", URL: u + ".jpg"}
	}

	return out
}

// 同一行里重复的无后缀 URL：无论注入的 Converter 是否去重，ResolveImages
// 都以去重后的集合产 final，两侧张数相等。
func TestResolveImagesDedupNoSuffixParity(t *testing.T) {
	raw := []string{"http://h/x", "http://h/x", "http://h/y"} // 重复的无后缀 URL

	online := &recordingConverter{dedupe: true} // 复刻 urlconvert：内部去重
	mediaOnline, err := ResolveImages(context.Background(), raw, Deps{Converter: online})
	if err != nil {
		t.Fatalf("online ResolveImages: %v", err)
	}

	mat := &recordingConverter{dedupe: false} // 不去重的 Converter
	mediaMat, err := ResolveImages(context.Background(), raw, Deps{Converter: mat, Strict: true})
	if err != nil {
		t.Fatalf("materialize ResolveImages: %v", err)
	}

	if len(mediaOnline) != len(mediaMat) {
		t.Fatalf("两种 Converter 产出张数不同：dedupe=%d，no-dedupe=%d", len(mediaOnline), len(mediaMat))
	}

	if len(mediaMat) != 2 {
		t.Fatalf("重复 URL 应去重到 2 张，实际 %d 张", len(mediaMat))
	}

	// 两侧 Converter 都应只收到去重后的 2 条：去重收敛在决策层，与注入实现是否去重无关。
	if len(online.got) != 2 || len(mat.got) != 2 {
		t.Fatalf("Converter 未收到去重后的 urls：online got=%v，materialize got=%v", online.got, mat.got)
	}
}

// 去重同时去空格：带前后空格的同一 URL 视为重复，且交给 Converter 的是 trim 后的形态
// （与 urlconvert.dedupePreservingOrder 一致）。
func TestResolveImagesDedupTrimsWhitespace(t *testing.T) {
	raw := []string{" http://h/x", "http://h/x ", "http://h/y"}

	mat := &recordingConverter{dedupe: false}
	media, err := ResolveImages(context.Background(), raw, Deps{Converter: mat, Strict: true})
	if err != nil {
		t.Fatalf("ResolveImages: %v", err)
	}

	if len(media) != 2 {
		t.Fatalf("去空格+去重后应为 2 张，实际 %d 张", len(media))
	}

	for _, u := range mat.got {
		if u != "http://h/x" && u != "http://h/y" {
			t.Fatalf("Converter 收到未 trim 的 url: %q", u)
		}
	}
}

// ConvertAll：带后缀图也交给 Converter，最终只送还原产物，原 URL 不再并进来。
func TestResolveImagesConvertAll(t *testing.T) {
	conv := &recordingConverter{dedupe: true}
	raw := []string{"https://x/a.jpg", "https://x/b"}

	media, err := ResolveImages(context.Background(), raw, Deps{Converter: conv, ConvertAll: true})
	if err != nil {
		t.Fatal(err)
	}

	if len(conv.got) != 2 || len(media) != 2 || media[0].Ref != "https://x/a.jpg.jpg" || media[1].Ref != "https://x/b.jpg" {
		t.Fatalf("带后缀图也该走 Converter、只送还原产物：got=%v media=%+v", conv.got, media)
	}

	// 不开时带后缀图照旧直发原 URL，不经 Converter。
	conv2 := &recordingConverter{dedupe: true}
	media, _ = ResolveImages(context.Background(), raw, Deps{Converter: conv2})
	if len(conv2.got) != 0 || media[0].Ref != "https://x/a.jpg" {
		t.Fatalf("默认应直发：got=%v media=%+v", conv2.got, media)
	}
}
