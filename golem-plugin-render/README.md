# 图片渲染插件

插件 ID 为 `render`，返回 PNG 原始字节，不自行发送消息。文本和 Markdown 使用项目内嵌字体直接绘制；HTML 通过纯 Go Ogre 引擎渲染。只需部署插件二进制，无需安装浏览器

## 能力契约

请求格式为 `application/json`，响应格式为 `image/png`。网页使用 Ogre 纯 Go 排版及光栅化，不启动浏览器：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `text` | string | 纯文本必填 | `render.image.text` 的 UTF-8 文本，保留空格和换行 |
| `markdown` | string | Markdown 必填 | `render.image.markdown` 的 Markdown 原文，与 `text` 互斥 |
| `html` | string | HTML 必填 | `render.image.html` 的 HTML 文档或片段，与其他内容字段互斥 |
| `font_size` | integer | 否 | 仅文本/Markdown 使用，范围 12–72，默认 30 |
| `width` | integer | 否 | 文本/Markdown 范围 240–1920、默认 1000；HTML 范围 1–4096、默认 1200 |
| `auto_width` | boolean | 否 | `true` 时按文字、Markdown 装饰或表格内容收窄画布，最大不超过 `width` |
| `font_color` | string | 否 | 仅文本/Markdown 使用，格式为 `#RRGGBB`，默认 `#202124` |
| `bg_color` | string | 否 | 仅文本/Markdown 使用，格式为 `#RRGGBB`，默认 `#FFFFFF` |
| `height` | integer | 否 | 仅 HTML 能力使用的画布高度，范围 1–4096，默认 630 |
| `tailwind_version` | string | 否 | 仅 HTML 能力使用，`v3`（默认）或 `v4`，提供对应版本的工具类解析 |

调用 `render.image.text`：

```json
{"text":"你好，Golem 👋\n第二行","font_size":32,"font_color":"#202124","bg_color":"#FFFFFF"}
```

在请求中加入 `"auto_width":true` 可按内容裁掉多余的左右留白，`width` 仍是最大宽度。例如：`{"text":"你好 👋","width":640,"auto_width":true}`

调用 `render.image.markdown`：

```json
{"markdown":"# 渲染预览 🌸\n\n**粗体**、*斜体* 和 `code`\n\n- 中文\n- 日本語\n- 한국어","width":640,"font_size":32}
```

Markdown 通过 Goldmark 解析后直接排版为位图。支持标题、段落、粗体、斜体、引用、列表、代码块、链接文字，以及 GFM 表格、任务列表和删除线。图片只显示替代文字；不打开链接、不获取本地或网络图片，也不执行 HTML

调用 `render.image.html`：

```json
{"html":"<body class='bg-slate-100'><main class='flex flex-col gap-4 p-8'><h1 class='text-4xl font-bold text-slate-900'>你好，世界！ 👋</h1><img src='https://example.com/cover.png' style='width:320px;height:180px;object-fit:cover;border-radius:12px'></main></body>","width":800,"height":500,"tailwind_version":"v3"}
```

HTML 使用 Ogre 的 Tailwind v3/v4 工具类和元素 `style` 属性排版；输出始终是指定尺寸 PNG。可渲染 HTML 文字、CJK 字符、来自插件 emoji 字体（包括彩色位图字形）的 emoji，以及 `<img src>` 中的公网 PNG、JPEG 和 SVG。主字体缺失的韩文字形会使用内嵌 Gowun Dodum 补齐；组合 emoji 使用受控 Twemoji 图片兜底，HTML emoji 最多 12 个。PNG/JPEG 通过受限 HTTPS/HTTP 请求预取、验证后再交给渲染器；SVG 会被限制为安全的基础矢量图形。每次请求最多 20 张远程图、图片响应最多 4 MiB/张，并限制总像素和渲染时间。

HTML 支持范围不是浏览器完整实现：`<style>`、`<link rel="stylesheet">` 和脚本不会执行或应用；CSS 限于 Ogre 支持的内联属性和 Tailwind 工具类。远程 CSS、CSS `url()` 背景图、`srcset`、本地文件图片、GIF/WebP 不支持；远程图片失败时会跳过该图片。为防止 SSRF，远程图片只允许 HTTP/HTTPS 默认端口和公网地址，私网、环回、链路本地地址及重定向到这些地址都会被拒绝。HTML 能力默认宽高为 1200×630，单边最多 4096 像素且总像素最多 16 Mi。

画布高度始终根据内容与换行自动调整，范围最多 8192 像素；启用 `auto_width` 后，宽度也按内容收窄，`width` 用作最大值。未启用时宽度仍为固定值。两个接口都限制 JSON 请求为 1 MiB、总像素为 16 Mi；PNG 不超过 SDK 的 4 MiB 上限。Markdown 另限制原文为 64 KiB，过大的表格或嵌套返回 `ResourceExhausted`

## 字体

插件将 `data/` 中提供的四个字体文件编译进二进制。要覆盖其中某一项，在**插件二进制所在目录**下创建 `data/render/`（正常安装时即 `plugins/data/render/`），放入对应文件：

| 覆盖文件 | 内嵌默认 | 用途 |
| --- | --- | --- |
| `regular.ttf` | Maple Mono NF CN Regular | 正文、代码 |
| `bold.ttf` | Maple Mono NF CN Bold | 标题、粗体、表头 |
| `italic.ttf` | Maple Mono NF CN Italic | 斜体 |
| `emoji.ttf` | Noto Color Emoji | 默认彩色 emoji；自定义字体的颜色取决于其字形格式 |

每个文件独立覆盖，只有非空、可解析的 TTF 会生效。文件不存在、为空、无效或缺少某个字形时，回退至对应的内嵌字体；样式字体缺字时再尝试正文。Maple Mono CN 未覆盖的谚文字形最后使用内嵌的 [Gowun Dodum](https://github.com/google/fonts/tree/16a2143d6f6d3a722f4c1bd96a76a637b952c412/ofl/gowundodum) 补齐。所有候选均缺字时返回 `FailedPrecondition`，不静默输出方框。字体按需缓存，更换后重启插件进程；不读取字体环境变量，也不扫描系统字体

字体均按 SIL Open Font License 1.1 分发：[Maple Mono](https://github.com/subframe7536/maple-font) 版权所有者为 The Maple Mono Project Authors，[Noto Color Emoji](https://github.com/googlefonts/noto-emoji) 为 Google Inc.，Gowun Dodum 为 The Gowun Dodum Project Authors。字体内保留原作者信息，[OFL 全文](data/fallback/OFL.txt) 随附

当前逐码点处理 emoji；ZWJ 家庭/职业、肤色修饰符和旗帜等多码点组合尚未做字形 shaping，可能显示为多个独立符号

## 构建与测试

```powershell
go test ./...
go test -tags=integration -run TestStandaloneRender -artifacts -outputdir $env:TEMP
go vet ./...
go build -o golem-plugin-render.exe .
```

也可在插件集合目录运行 `task build:render`。从旧版升级时请替换 `golem-plugin-image` 的安装与启用配置，并将旧能力名 `image.text` 改为 `render.image.text`
