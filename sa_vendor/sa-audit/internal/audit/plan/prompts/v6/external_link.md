## checks.external_link：外链与导流地址
检测强度 {{.Mode}}：{{.ModeDesc}}
在文本和图片里找这些形态，evidence 写还原后的地址：明文 URL（http://、https://、www.）；带后缀的裸域名（abc.com、xyz.top）；IPv4/IPv6（含端口、十进制或十六进制写法）；短链（t.cn、dwz.cn、bit.ly 等，不要展开）；应用跳转协议（weixin://、tg:// 等）；变形写法（abc[.]com、abc点com、abc dot com、全角字符、被空格或换行拆开）。
白名单（完整域名一致才算，abc.com.evil.com 不算白名单）：{{.Whitelist}}。只出现白名单地址时 hit=false。
黑名单（出现即 hit=true）：{{.Blacklist}}。
邮箱归 contact，不算外链；没有具体地址的引流话术不算外链。
