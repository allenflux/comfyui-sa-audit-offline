// Package imagebytes 是图片字节层面的探测、还原、转码与压缩。
//
// 拆出来单独成包的理由与旧版 Python 实现那边把 image_utils 从 url_utils 拆出来一样：
// 这一层是整条链路最需要测试、也最容易写错的部分（历史上「修复解码」「修复解码方式」
// 「处理二进制混淆头」几次都没修对），它不该因为要起 HTTP / MinIO 才能跑测试。
//
// 本包只依赖标准库、x/image、mimetype 与**可选的**外部 ffmpeg 可执行文件。
// ffmpeg 缺失时一切 ffmpeg 能力降级，但绝不能因此把正常图片判成失败。
//
// 处理的上游形态：CDN 上有一类图片，前若干字节被一个短密钥循环 XOR 混淆
// （线上实测：前 96 字节，密钥 "2020-zq3-888"），其余部分是明文 JPEG。
package imagebytes

import (
	_ "image/gif"  // 注册 GIF 解码器
	_ "image/jpeg" // 注册 JPEG 解码器
	_ "image/png"  // 注册 PNG 解码器

	_ "golang.org/x/image/bmp"  // 注册 BMP 解码器
	_ "golang.org/x/image/tiff" // 注册 TIFF 解码器
	_ "golang.org/x/image/webp" // 注册 WebP 解码器（只有解码，没有编码）
)
