# video-lt 视频接入

## 启用与定价

在 Sub2API 新建 `platform=video-lt` 的分组和 API Key 类型的上游账号。后台新建时预填分组名 `video-lt`，模型列表使用 `owned_by: "video-lt"`。账号填 HFsyAPI Key，Base URL 默认 `https://www.hfsyapi.cn`。开启出站域名白名单的部署需允许该域名。连接测试和模型同步只读取上游 `/v1/models`。

分组的「视频生成计费」按具体 ID 单独定价。每个型号使用其自身的 `480p`、`720p`、`1080p` 或 `4k` 档。公开别名优先查别名价格，缺省再查映射后的上游 ID。按别名开放时应让各账号的目标模型具有相同参数、分辨率和计费单位，并为公开别名设置分组价格，供创作页面报价。开通前先配置价格和账号映射，再开放分组白名单。正常计费模式下缺价拒绝创建，不回退到分组通用视频单价。

- **余额/次** 适用于 `happywan-480-fixed-nv`、`happywan-720-fixed-nv`、`happywan-1080-fixed-nv`、`sd-2.5-flash-720-fixed`、`sd-2.6-flash-720-fixed` 和 `minimax-h3`。每个成功任务计一次。
- **余额/秒** 适用于其余型号。使用请求中 `duration` 的整数秒数。提交时保存单价、分辨率、计费单位与分组倍率，异步完成后按快照结算。

[上游价目表](https://www.hfsyapi.cn/pricing) 的显示币种为人民币。后台使用本站余额单位。请按部署的充值与赠金规则制定零售价，系统不执行汇率换算。上游型号简介有时沿用按秒文字，固定价以价目表的实际计价单位为准。

### 公开列表与旧调用

默认目录有 32 个型号。新建账号时，后台只预选这些型号。已配置映射的账号可以在 `extra.video_lt_hidden_models` 中填写要从公开目录收起的名称数组，按映射左侧的完整 ID 精确匹配。例如 `["sd-2-fast-480","sd-2-fast-720"]`。同组其他账号公开的同名型号仍可见。此设置只影响模型发现，直接请求仍须通过分组权限和账号映射检查。若要禁止调用，请调整准入配置。不要删除仍被旧集成使用的映射和价格。

### 型号能力与参考素材

`backend/internal/service/hfsy_video_models.go` 维护型号及操作，`video_lt_catalog.go` 生成版本化的 `video_capabilities`。`GET /v1/models` 先按分组、账号映射与渠道筛选，再以公开 ID 下发限制。允许不同分组具有不同规格。同一分组内，若多个可选账号把同一 ID 映射到互不兼容的规格，该名称不会作为一条确定的能力展示。复合分组还要核对实际协议归属。目录不下发账号凭据或私有映射目标。

同一协议、既有字段范围内增减型号或调整限制时，更新服务端声明与契约用例，在 `backend` 执行 `go generate ./cmd/video-lt-catalog` 刷新后台默认选项。可用 `go run ./cmd/video-lt-catalog` 导出数据，供客户端下次构建刷新离线说明。在线目录优先。新增传输格式、操作语义或客户端不支持的规则需要独立升级相应能力。服务端继续核验提交请求和结算价格。

普通素材与 `video_url` 原片分别受 `files.image`、`files.video`、`files.audio` 和 `files.source` 限制。`recommendedBytes` 只作建议，`uploadOnlyBytes` 只约束站内直传。首尾帧与普通参考数组互斥。编辑原片需选择与原片时长相符的输出秒数，扩展只计新增秒数。Muse 使用 `videos[0]`。直接传外部 URL 时不会由网关下载，媒体的可达性与实际属性由上游校验。

## 原生调用与任务归属

| 操作 | 接口 |
| --- | --- |
| 获取模型 | `GET /v1/models` |
| 创建 | `POST /v1/video/create` |
| 查询 | `GET /v1/video/query/{id}` 或 `POST /v1/video/query/{id}`。同样支持 `/v1/video/query?id={id}`，查询不需要请求体 |

HFsyAPI 独立分组也可使用 `POST /v1/videos/generations` 和 `GET /v1/videos/{id}`，请求和响应仍采用 HFsyAPI JSON。组合分组使用上表的原生接口。

启用 `billing.inflight_reservation.enabled` 后，余额模式会按创建时的报价冻结金额。成功时从冻结金额结算，失败或过期时退回。

当 iAgent 站点代理到同一套 Sub2API 时，客户端可在两个域名间沿用上表的原生路径、JSON、同一把分组 Key 及已创建任务的 ID。直连 HFsy 官方服务时使用 HFsy Key 和上游模型 ID。

按型号校验 JSON。Wan 3.0、HappyWan 和 Seedance 2.6 的普通生成示例中还列出 `size: "large"`，可省略。Wan 3.0 另支持布尔值 `watermark`。首尾帧和原片模式请按各自的参数表填写。账号映射仅替换 `model`。媒体验证、计费和任务归属仍按本平台的分组与令牌执行。

所有请求使用同一把绑定了分组的 Sub2API Key。创建返回 `id`。查询在 `data.status` 返回 `queued`、`in_progress`、`completed` 或 `failed`。成功后 `data.video_url` 和 `data.result_url` 提供同一个视频地址，失败原因见 `data.fail_reason`。已受理任务会在后台查询和结算，提交者可以断开连接。任务查询始终与原用户、分组、Key 和上游账号绑定。保留创建返回的 ID，后续使用它查询。

## 型号、时长与素材

图、视频、音频三项表示各自的数量上限。各系列的总数量和总时长限制仍然适用。原片、首帧、尾帧与普通参考数组分别按下方的规则填写。

| 系列 | 型号 | 输出时长 | 图 / 视频 / 音频 | 特殊模式 |
| --- | --- | --- | --- | --- |
| 阿里云 Wan 3.0 | `wan-3.0-480`、`wan-3.0-720` | 2–30 秒 | 10 / 5 / 5 | 多参考 |
| 阿里云 HappyWan | `happywan-480`、`happywan-720`、`happywan-1080` | 4–45 秒 | 50 / 10 / 10 | 首帧、首尾帧 |
| HappyWan NV | `happywan-480-nv`、`happywan-720-nv`、`happywan-1080-nv` | 4–45 秒 | 50 / 0 / 10 | 首帧、首尾帧 |
| HappyWan NV 固定价 | `happywan-480-fixed-nv`、`happywan-720-fixed-nv`、`happywan-1080-fixed-nv` | 4–45 秒 | 50 / 0 / 10 | 首帧、首尾帧 |
| Meta Muse Video 2.0 | `muse-video-2.0` | 4–60 秒 | 20 / 5 / 5 | 单首帧 |
| Muse 编辑 | `muse-video-2.0-edit` | 4–30 秒 | 20 / 5 / 5 | 原片必填 |
| Muse 续写 | `muse-video-2.0-extend` | 4–60 秒 | 20 / 5 / 5 | 原片必填，建议先用 4–30 秒 |
| 快手可灵 Kling 4.5 | `kling-4.5-480`、`kling-4.5-1080` | 4–45 秒 | 0 / 0 / 0 | 文生视频、首尾帧 |
| Seedance 2.6 | `sd-2.6-720`、`sd-2.6-1080`、`sd-2.6-4k` | 4–30 秒 | 30 / 10 / 10 | 编辑 |
| Seedance 2.6 Flash | `sd-2.6-flash-480`、`sd-2.6-flash-720`、`sd-2.6-flash-1080`、`sd-2.6-flash-720-fixed` | 4–30 秒 | 10 / 5 / 5 | 编辑 |
| Seedance 2.5 | `sd-2.5-480`、`sd-2.5-720`、`sd-2.5-1080` | 4–30 秒 | 30 / 10 / 10 | 首帧、首尾帧、编辑、扩展 |
| Seedance 2.5 Flash | `sd-2.5-flash-480`、`sd-2.5-flash-720`、`sd-2.5-flash-720-fixed` | 4–30 秒 | 10 / 5 / 5 | 首帧、首尾帧、编辑、扩展 |
| Seedance 2 Mini | `sd-2-mini-480`、`sd-2-mini-720` | 4–15 秒 | 9 / 3 / 3 | 视频参考需配图 |
| MiniMax H3 | `minimax-h3` | 5–15 秒 | 1–9 / 0 / 3 | 至少一张图 |

### 兼容型号

| 系列 | 型号 | 输出时长 | 图 / 视频 / 音频 | 特殊模式 |
| --- | --- | --- | --- | --- |
| Seedance 2.5 | `sd-2.5-4k` | 4–30 秒 | 30 / 10 / 10 | 首帧、首尾帧、编辑、扩展 |
| Seedance 2 Fast | `sd-2-fast-480`、`sd-2-fast-720` | 4–15 秒 | 9 / 3 / 3 | 视频参考需配图 |
| Seedance 2 VIP | `sd-2-vip-480`、`sd-2-vip-720`、`sd-2-vip-1080`、`sd-2-vip-4k` | 4–15 秒 | 9 / 3 / 3 | 480p、720p 视频参考需配图 |
| 历史 VIP 名称 | `sd-2-vip` | 5–15 秒 | 9 / 3 / 3 | 不在当前账号目录中，请勿新建映射 |

### 各系列的特殊要求

- **Wan 3.0 和 Seedance 2** 的参考视频和音频每段 3–10 秒，每类累计不超过 15 秒。参考视频短边为 720–2160 px。普通生成传 `orientation`。这里的 `wan-3.0-720` 和百炼分组的 `wan3.0-video` 使用不同请求格式。
- **HappyWan** 最多 50 个素材。参考视频每段 1–30 秒，合计不超过输出时长。音频每段 3–45 秒，合计最多 45 秒。NV 型号省略 `videos`。首尾帧模式由首帧决定比例，省略画幅和参考数组。
- **Muse** 必填 `resolution: "720p"` 和 `ratio`，指定首帧时也要保留。编辑或续写把原片放在 `videos[0]`。每段视频至少 4 秒，合计最多 30 秒。续写只返回新增片段。
- **Kling** 文生视频填 `function_mode: "prompt"` 和对应的 `resolution`。首尾帧模式传 `start_image_url` 与 `end_image_url`，省略上述两个字段和 `ratio`。
- **Seedance 2.5 和 2.6** 的参考视频和音频每段 2–30 秒，每类累计最多 30 秒。普通生成使用素材时，按各自的数组顺序在提示词中引用 `@image1`、`@video1` 或 `@audio1`。编辑用 `mode: "edit"` 加 `video_url`，时长填原片秒数。2.5 还可用 `mode: "extend"`，时长填新增秒数。原片模式省略 `videos`、首尾帧、画幅和方向。

## 各模式请求示例

以下 JSON 均使用 `POST /v1/video/create`、`Content-Type: application/json` 和 `Authorization: Bearer <分组 Key>`。示例域名只用于展示字段，请替换为可供上游读取的 HTTP(S) 文件链接。每个请求只创建一条任务。提交后如果网络中断，应先查任务记录，避免重复创建。

### 阿里云

[Wan 3.0 参数表](https://www.hfsyapi.cn/docs/api?model=wan-3.0-720) 的提示词最多 5,000 字符。简介只列图片与音频，参数表和请求示例还包含 `videos`。按普通视频参考传入。`orientation` 使用 `portrait` 或 `landscape`。

```json
{"model":"wan-3.0-720","orientation":"portrait","ratio":"9:16","prompt":"沿用 @video1 的运镜拍摄雪山。","duration":5,"videos":["https://cdn.example/motion.mp4"]}
```

[HappyWan 普通版](https://www.hfsyapi.cn/docs/api?model=happywan-720) 和 [NV 固定价](https://www.hfsyapi.cn/docs/api?model=happywan-720-fixed-nv) 最多 15,000 字符。普通参考使用 `ratio`，首帧与首尾帧不和普通参考数组一起发送。视频总时长不能超过生成时长。NV 的请求表没有 `videos`，提示词也不要引用不存在的 `@video1`。

```json
{"model":"happywan-720-fixed-nv","duration":42,"prompt":"以首帧开场，镜头跟随白帆驶出港口。","start_image_url":"https://cdn.example/harbour.jpg"}
```

### Meta

[Muse 生成](https://www.hfsyapi.cn/docs/api?model=muse-video-2.0) 可单独传首帧，仍然需要 `ratio` 与 `resolution`。[编辑](https://www.hfsyapi.cn/docs/api?model=muse-video-2.0-edit) 和 [续写](https://www.hfsyapi.cn/docs/api?model=muse-video-2.0-extend) 的简介和错误提示要求至少一个原片。即使简写示例漏了该字段，也请把原片放到 `videos[0]`。编辑填成片秒数，续写填新增秒数，均不传 `mode`、`video_url` 或首尾帧。

```json
{"model":"muse-video-2.0-edit","duration":8,"resolution":"720p","ratio":"16:9","prompt":"保留原片动作，把背景换成海边。","videos":["https://cdn.example/source-8s.mp4"]}
```

```json
{"model":"muse-video-2.0-extend","duration":5,"resolution":"720p","ratio":"16:9","prompt":"镜头缓慢拉远，小船驶入远处的薄雾。","videos":["https://cdn.example/source-8s.mp4"]}
```

Muse 的具体型号参数表标注提示词上限 20,000 字符，错误提示标注 10,000。续写的参数表与错误提示上限为 60 秒，简介标注 30 秒。网关按参数表实现，首次对接可先使用不超过 10,000 字符、续写不超过 30 秒的请求。编辑以该型号的参数表和简介为准，上限 30 秒。

### 快手可灵

[Kling 4.5 示例](https://www.hfsyapi.cn/docs/api?model=kling-4.5-1080) 将文字生成与首尾帧分开。提示词最多 10,000 字符。文生视频的分辨率须与型号一致。首尾帧按文档给出的双帧示例开放，不假设支持单首帧。

```json
{"model":"kling-4.5-1080","function_mode":"prompt","resolution":"1080p","ratio":"16:9","prompt":"远景，积雪从树枝上滑落。","duration":4}
```

```json
{"model":"kling-4.5-480","start_image_url":"https://cdn.example/start.jpg","end_image_url":"https://cdn.example/end.jpg","prompt":"平稳地从第一个构图移至第二个构图。","duration":5}
```

### Seedance

[2.6 Flash](https://www.hfsyapi.cn/docs/api?model=sd-2.6-flash-720) 与 [2.6 标准版](https://www.hfsyapi.cn/docs/api?model=sd-2.6-4k) 对应 10 / 5 / 5 和 30 / 10 / 10 两种素材容量，提示词上限均为 15,000。普通模式须传 `orientation`。有素材时须在提示词中引用，按图片、视频、音频各自的数组从 1 起编号。原片编辑使用单独的模式参数，可附带图片和音频。

```json
{"model":"sd-2.6-flash-720","prompt":"让 @image1 中的帆船在湖面缓慢前行。","orientation":"landscape","ratio":"21:9","duration":6,"images":["https://cdn.example/sail.jpg"]}
```

```json
{"model":"sd-2.6-4k","mode":"edit","video_url":"https://cdn.example/source-6s.mp4","prompt":"把环境照明调整为夕阳色调。","duration":6}
```

[2.5](https://www.hfsyapi.cn/docs/api?model=sd-2.5-720) 使用相同的普通模式和编辑模式，另外支持首尾帧、`mode: "extend"`。选型时如需锁定首尾帧或扩展原片，请保留 2.5。2.6 没有这两种模式。2.5 和 2.6 支持 16:9、9:16、4:3、3:4、1:1、21:9。

```json
{"model":"sd-2.5-720","mode":"extend","video_url":"https://cdn.example/source-6s.mp4","prompt":"向后扩展，跟拍帆船经过灯塔。","duration":4}
```

[Seedance 2](https://www.hfsyapi.cn/docs/api?model=sd-2-fast-480) 上限 10,000 字符，当前价目表中的型号合计最多 12 个普通参考素材。VIP 使用参考素材时须在提示词中引用。历史 ID `sd-2-vip` 按旧版参数表处理，5–15 秒、最多 15,000 字符，音频与视频参考都需配图。

### MiniMax H3

[MiniMax H3](https://www.hfsyapi.cn/docs/api?model=minimax-h3) 至少一张图，最多 7,000 字符。用 `orientation` 选 16:9 或 9:16，可传布尔值 `watermark`。

```json
{"model":"minimax-h3","prompt":"白色小猫缓缓抬头。","orientation":"portrait","duration":5,"images":["https://cdn.example/cat.png"],"watermark":false}
```

## 文件直传与校验边界

iAgent 可将本地素材直传 R2 后使用公开链接。素材上传授权按实际映射的型号返回规则。一个别名对应多个有效账号时，素材必须同时满足这些账号的要求。未提供可读取元数据的公网链接由上游校验实际文件，不额外下载素材探测。

| 系列 | 图片 | 视频 | 音频 |
| --- | --- | --- | --- |
| Wan 3.0、Seedance 2 | JPG、PNG、WebP、GIF，合计 200 MB | MP4、MOV，单段 200 MB | MP3、WAV、M4A、AAC、OGG、WebM，单段 15 MB |
| HappyWan | JPG、PNG、WebP、BMP，单张 20 MB，短边至少 400 px | MP4、MOV，单段 100 MB，NV 不接受 | MP3、WAV，单段 15 MB |
| Muse | JPG、PNG、WebP、GIF，合计 200 MB | MP4、MOV，本站单段 200 MB | MP3、WAV，本站单段 15 MB |
| Kling | 首尾帧各一张，本站直传使用图片类型 | 不接受 | 不接受 |
| Seedance 2.5、2.6 | JPG、PNG、WebP、GIF，合计 200 MB | MP4、MOV，单段 200 MB | MP3、WAV，单段 15 MB |
| H3 | JPG、PNG、WebP、GIF，单张 20 MB | 不接受 | 与 Seedance 2 相同 |

## SD 型号取舍

本次核对价格表列出的 36 个 `sd-` 型号，默认展示 15 个。保留两款 Mini 和六款 2.5，选入七款 2.6。Fast 与 VIP 的常用规格已由新档位覆盖，旧 2.5 4K 仍可用于依赖首尾帧或扩展的历史工作流。Flash 覆盖 480p、720p、1080p 与固定价 720p，标准版覆盖 720p、1080p 和 4K。按本次上游公示价，Flash 720p 按秒 ¥0.12，固定价 ¥2.60，从 22 秒起固定价更低。这个分界只适用于该组上游报价，客户端不自动切换用户选择的型号。

本批未增加 2.5 的重复价格档、SD 的 NV 变体、2.6 Flash 480p 固定价和 2.5 的样片与正片流程。NV 可以节省无参考视频的成本，代价是减少可用素材类型。480p 固定价在 30 秒时最多省 ¥0.30。样片转正片还需要单独处理关联任务的归属与两次计费。
