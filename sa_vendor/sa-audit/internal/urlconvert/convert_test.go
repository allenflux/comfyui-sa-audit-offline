package urlconvert

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/image/bmp"
)

// fakeUploader 记下被上传的字节，避免测试真去打 MinIO。
type fakeUploader struct {
	mu   sync.Mutex
	last []byte
	mime string
	err  error
}

func (f *fakeUploader) UploadBytes(_ context.Context, data []byte, mime string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	f.last = append([]byte(nil), data...)
	f.mime = mime

	return "https://img.test/bucket/fake.jpg", nil
}

func (f *fakeUploader) uploaded() ([]byte, string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.last, f.mime
}

// fixture 读 imagebytes 包的样本（同一批字节，两个包共用）。
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	p := filepath.Join("..", "imagebytes", "testdata", name)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读样本 %s 失败: %v", p, err)
	}

	return data
}

// serve 起一个假上游，按路径返回不同内容。
func serve(t *testing.T, routes map[string]func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for path, h := range routes {
		mux.HandleFunc(path, h)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return srv
}

func newTestService(up *fakeUploader) *Service {
	return NewService(up)
}

func bin(body []byte, ct string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.Write(body)
	}
}

// ── 1. 带图片扩展名 → 直接返回原 URL ────────────────────────────────────

func TestURLWithImageExtensionReturnsDirectly(t *testing.T) {
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/photo.jpg": bin(fixture(t, "plain_baseline.jpg"), "image/jpeg"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/photo.jpg")

	if got.Status != "ok" || got.Type != "image_url" {
		t.Fatalf("应直接返回原 URL，得到 %+v", got)
	}
	if got.URL != srv.URL+"/photo.jpg" {
		t.Errorf("URL=%q，应原样返回", got.URL)
	}
	if data, _ := up.uploaded(); data != nil {
		t.Error("这条分支不该上传任何东西")
	}
	// image_url 分支不带 mime_type / size（对齐旧版 Python 实现的 dict 只设三个键）
	if got.MimeType != "" || got.Size != 0 {
		t.Errorf("image_url 分支不该带 mime_type/size，得到 %+v", got)
	}
}

// AlwaysDownload：带后缀的地址也下载、上传，不再原样返回。
func TestAlwaysDownloadSkipsDirectReturn(t *testing.T) {
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/photo.jpg": bin(fixture(t, "plain_baseline.jpg"), "image/jpeg"),
	})
	up := &fakeUploader{}
	got := newTestService(up).AlwaysDownload().ConvertOne(context.Background(), srv.URL+"/photo.jpg")

	if got.Status != "ok" || got.Type == "image_url" || got.URL == srv.URL+"/photo.jpg" {
		t.Fatalf("开了 AlwaysDownload 应下载上传，得到 %+v", got)
	}
	if data, _ := up.uploaded(); data == nil {
		t.Error("应把下载到的字节交给 uploader")
	}
}

// TestJPGURLWithAVIFContentIsTranscoded 是「后缀撒谎」那批图的核心用例：
// 文件名 .jpg、Content-Type 也写 image/jpeg，内容却是 AVIF。
// 光看后缀直接透传的话，链路上没有一环会发现，最后卡在下游。
func TestJPGURLWithAVIFContentIsTranscoded(t *testing.T) {
	requireFFmpegInURLConvert(t)
	avif := fixture(t, "plain.avif")
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/liar.jpg": bin(avif, "image/jpeg"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/liar.jpg")

	if got.Status != "ok" || got.Type != "s3_url" {
		t.Fatalf("后缀撒谎的图应走下载转码，得到 %+v", got)
	}
	if got.MimeType != "image/jpeg" {
		t.Errorf("应转码成 JPEG，得到 %q", got.MimeType)
	}
	data, _ := up.uploaded()
	if len(data) == 0 || !bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}) {
		t.Error("上传的应是转码后的 JPEG，不是原始 AVIF")
	}
}

func TestJPGURLWithRealJPEGStillReturnsDirectly(t *testing.T) {
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/real.jpg": bin(fixture(t, "plain_baseline.jpg"), "image/jpeg"),
	})
	got := newTestService(&fakeUploader{}).ConvertOne(context.Background(), srv.URL+"/real.jpg")
	if got.Type != "image_url" {
		t.Errorf("真 JPEG 仍应直接返回原 URL，得到 %+v", got)
	}
}

// TestSniffFailureFallsBackToDirectReturn：探测这一步不该变成新的失败点。
func TestSniffFailureFallsBackToDirectReturn(t *testing.T) {
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/boom.png": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "nope", http.StatusInternalServerError)
		},
	})
	got := newTestService(&fakeUploader{}).ConvertOne(context.Background(), srv.URL+"/boom.png")
	if got.Type != "image_url" {
		t.Errorf("探测失败应按后缀放行，得到 %+v", got)
	}
}

// ── 2. 无扩展名 → 下载 + 还原链 ────────────────────────────────────────

func TestNormalJPEGPassesThrough(t *testing.T) {
	jpg := fixture(t, "plain_baseline.jpg")
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/1": bin(jpg, "image/jpeg"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/image/1")

	if got.Status != "ok" || got.Type != "s3_url" || got.MimeType != "image/jpeg" {
		t.Fatalf("正常 JPEG 应上传，得到 %+v", got)
	}
	if got.Size != len(jpg) {
		t.Errorf("size=%d，期望 %d", got.Size, len(jpg))
	}
	data, _ := up.uploaded()
	if !bytes.Equal(data, jpg) {
		t.Error("未超 400KB 的正常图应原样上传")
	}
}

func TestPNGPassesThrough(t *testing.T) {
	png := fixture(t, "plain.png")
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/png": bin(png, "application/octet-stream"),
	})
	got := newTestService(&fakeUploader{}).ConvertOne(context.Background(), srv.URL+"/image/png")
	if got.MimeType != "image/png" {
		t.Errorf("魔术字节应压过 Content-Type，得到 %q", got.MimeType)
	}
}

// TestObfuscatedImageIsRestoredNotButchered：混淆头必须被还原成完整图，
// 而不是从标记处硬切一刀。
func TestObfuscatedImageIsRestoredNotButchered(t *testing.T) {
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/obf": bin(fixture(t, "obfuscated_baseline.bin"), "text/base64.jpg"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/image/obf")

	if got.Status != "ok" || got.MimeType != "image/jpeg" {
		t.Fatalf("混淆图应被还原，得到 %+v", got)
	}
	data, _ := up.uploaded()
	if !bytes.Equal(data, fixture(t, "plain_baseline.jpg")) {
		t.Error("还原结果应与明文样本逐字节相同")
	}
}

// TestUnrecoverableCiphertextIsRejected：还原不出来的密文绝不能被
// Content-Type(text/base64.jpg) 规范化成 image/jpeg 原样传上去。
func TestUnrecoverableCiphertextIsRejected(t *testing.T) {
	junk := bytes.Repeat([]byte{0x9C, 0x4E, 0x71}, 400)
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/bad": bin(junk, "text/base64.jpg"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/image/bad")

	if got.Status != "error" {
		t.Fatalf("解不开的密文必须报错，得到 %+v", got)
	}
	if !strings.Contains(got.Error, "该错误重试无效") {
		t.Errorf("对外文案必须说明重试无效，得到 %q", got.Error)
	}
	if data, _ := up.uploaded(); data != nil {
		t.Error("判错的东西绝不能被上传")
	}
}

func TestBrokenJPEGRemnantIsRejected(t *testing.T) {
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/remnant": bin(fixture(t, "broken_current_output.jpg"), "image/jpeg"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/image/remnant")
	if got.Status != "error" {
		t.Fatalf("坏残片必须报错，得到 %+v", got)
	}
	if data, _ := up.uploaded(); data != nil {
		t.Error("坏残片绝不能被上传")
	}
}

func TestBase64TextStillWorks(t *testing.T) {
	jpg := fixture(t, "plain_baseline.jpg")
	body := []byte("data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpg))
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/b64": bin(body, "text/plain"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/image/b64")

	if got.Status != "ok" || got.MimeType != "image/jpeg" {
		t.Fatalf("base64 文本应被解出来，得到 %+v", got)
	}
	data, _ := up.uploaded()
	if !bytes.Equal(data, jpg) {
		t.Error("解出来的应与原图一致")
	}
}

func TestBase64WithWhitespaceAndURLSafeAlphabet(t *testing.T) {
	jpg := fixture(t, "plain_baseline.jpg")
	// URL-safe 字母表 + 每 76 字符插一个换行 + 去掉 padding
	enc := strings.TrimRight(base64.URLEncoding.EncodeToString(jpg), "=")
	var wrapped strings.Builder
	for i := 0; i < len(enc); i += 76 {
		wrapped.WriteString(enc[i:min(i+76, len(enc))])
		wrapped.WriteString("\n")
	}
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/b64u": bin([]byte(wrapped.String()), "text/plain"),
	})
	got := newTestService(&fakeUploader{}).ConvertOne(context.Background(), srv.URL+"/image/b64u")
	if got.Status != "ok" || got.MimeType != "image/jpeg" {
		t.Fatalf("URL-safe + 换行 + 缺 padding 的 base64 也应能解，得到 %+v", got)
	}
}

func TestEmbeddedImageBehindJunkHeaderIsExtracted(t *testing.T) {
	png := fixture(t, "plain.png")
	body := append(bytes.Repeat([]byte{0xDE, 0xAD}, 64), png...)
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/emb": bin(body, "application/octet-stream"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/image/emb")

	if got.Status != "ok" || got.MimeType != "image/png" {
		t.Fatalf("应扫出内嵌 PNG，得到 %+v", got)
	}
	data, _ := up.uploaded()
	if !bytes.Equal(data, png) {
		t.Error("上传的应是切出来的干净 PNG")
	}
}

func TestXMLErrorPageIsNotDisguisedAsAnImage(t *testing.T) {
	body := []byte(`<?xml version="1.0"?><Error><Code>AccessDenied</Code></Error>`)
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/xml": bin(body, "image/jpeg"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/image/xml")
	if got.Status != "error" {
		t.Fatalf("XML 错误页必须被判错，得到 %+v", got)
	}
	if data, _ := up.uploaded(); data != nil {
		t.Error("XML 错误页绝不能被上传")
	}
}

func TestAudioPretendingToBeAnImageIsRejected(t *testing.T) {
	requireFFmpegInURLConvert(t)
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/wav": bin(silentWAV(), "image/jpeg"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/image/wav")
	if got.Status != "error" {
		t.Fatalf("纯音频必须被判错，得到 %+v", got)
	}
	if data, _ := up.uploaded(); data != nil {
		t.Error("音频绝不能被当成图片上传")
	}
}

// ── 3. MIME 兜底与转码 ────────────────────────────────────────────────

func TestContentTypeNormalisation(t *testing.T) {
	// 认不出魔术字节时才轮到 Content-Type；复合子类型要规范化成正经 MIME
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/ct": bin(bytes.Repeat([]byte{0x2A}, 300), "text/base64.jpg; charset=utf-8"),
	})
	got := newTestService(&fakeUploader{}).ConvertOne(context.Background(), srv.URL+"/image/ct")
	// 规范化成 image/jpeg 之后过不了 LooksLikeValidImage，最终判错 ——
	// 这正是那道关存在的意义（不然密文会被原样传上去还报 ok）
	if got.Status != "error" {
		t.Fatalf("规范化后仍解不开的应判错，得到 %+v", got)
	}
	if !strings.Contains(got.Error, "image/jpeg") {
		t.Errorf("错误文案应带上游声明的 Content-Type（规范化后），得到 %q", got.Error)
	}
}

func TestBMPIsDownloadedAndTranscoded(t *testing.T) {
	bmp := makeBMP(t)
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/pic.bmp": bin(bmp, "image/bmp"),
	})
	up := &fakeUploader{}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/pic.bmp")
	if got.Status != "ok" || got.MimeType != "image/jpeg" {
		t.Fatalf("BMP 不在原生白名单里，应下载并转码，得到 %+v", got)
	}
}

func TestNativeFormatURLsStillReturnDirectly(t *testing.T) {
	for _, tc := range []struct {
		path string
		body []byte
	}{
		{"/a.jpg", fixture(t, "plain_baseline.jpg")},
		{"/a.png", fixture(t, "plain.png")},
	} {
		srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
			tc.path: bin(tc.body, ""),
		})
		got := newTestService(&fakeUploader{}).ConvertOne(context.Background(), srv.URL+tc.path)
		if got.Type != "image_url" {
			t.Errorf("%s 是原生格式，应直接返回原 URL，得到 %+v", tc.path, got)
		}
	}
}

// ── 4. 上传失败与异常 ─────────────────────────────────────────────────

func TestUploadFailureBecomesError(t *testing.T) {
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/x": bin(fixture(t, "plain_baseline.jpg"), "image/jpeg"),
	})
	up := &fakeUploader{err: errFakeUpload}
	got := newTestService(up).ConvertOne(context.Background(), srv.URL+"/image/x")
	if got.Status != "error" || !strings.Contains(got.Error, "上传炸了") {
		t.Fatalf("上传失败应原样透出错误，得到 %+v", got)
	}
}

func TestUpstream403BecomesError(t *testing.T) {
	srv := serve(t, map[string]func(http.ResponseWriter, *http.Request){
		"/image/403": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "forbidden", http.StatusForbidden)
		},
	})
	got := newTestService(&fakeUploader{}).ConvertOne(context.Background(), srv.URL+"/image/403")
	if got.Status != "error" || !strings.Contains(got.Error, "403") {
		t.Fatalf("上游 403 应报错并带状态码，得到 %+v", got)
	}
}

func TestEmptyURLIsError(t *testing.T) {
	got := newTestService(&fakeUploader{}).ConvertOne(context.Background(), "   ")
	if got.Status != "error" || got.Error != "URL 为空" {
		t.Fatalf("空 URL 应报错，得到 %+v", got)
	}
}

var errFakeUpload = errors.New("上传炸了")

func requireFFmpegInURLConvert(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("本机没有 ffmpeg，跳过（镜像 builder 层装了，构建关卡会真跑）")
	}
}

// silentWAV 造一段 0.1 秒静音 WAV。必须是 ffmpeg 真能解开的**音频**，
// 才测得出「能解码 ≠ 是图片」。
func silentWAV() []byte {
	const sampleRate, numSamples = 44100, 4410
	dataBytes := numSamples * 2
	var b bytes.Buffer
	le32 := func(v uint32) { b.Write([]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}) }
	le16 := func(v uint16) { b.Write([]byte{byte(v), byte(v >> 8)}) }
	b.WriteString("RIFF")
	le32(uint32(36 + dataBytes))
	b.WriteString("WAVEfmt ")
	le32(16)
	le16(1)
	le16(1)
	le32(sampleRate)
	le32(sampleRate * 2)
	le16(2)
	le16(16)
	b.WriteString("data")
	le32(uint32(dataBytes))
	b.Write(make([]byte, dataBytes))

	return b.Bytes()
}

func makeBMP(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 40, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 6), uint8(y * 6), 128, 255})
		}
	}
	var buf bytes.Buffer
	if err := bmp.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}
