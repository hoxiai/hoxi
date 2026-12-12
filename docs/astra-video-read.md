# Astra 视频分析与视频生成

`gpt-6.3-astra` 是对话模型。它在 OpenAI Responses API 中使用 [`video_read`](https://developers.openai.com/api/docs/guides/tools-video-understanding) 分析视频，**不输出视频**。不要配置为 `category: video` 或添加 `modalities.output: ["video"]`。

## 使用

1. 选择 Hoxi 原生引擎，配置 OpenAI API Key 和官方 `https://api.openai.com/v1`，选择 `gpt-6.3-astra`。不从模型名推断 Codex OAuth、CLI 或第三方中转支持此工具。
2. 在启动 Hoxi 的环境中安装 `ffmpeg` 和 `ffprobe`，两者都需要在 `PATH` 上且支持 `fd:`。可用 `ffmpeg -hide_banner -h protocol=fd` 检查。只使用可信的视频和本机解码器。
3. 拖入一段短录屏，提问如「检查第 2 到 6 秒，指出点击保存后出现了什么变化，并给出时间戳」。先检查输入框的能力提示，再核对每次桌面审批中的文件名、读取区间、画面或音频选项和外发目标。
4. 如需生成新视频，另在「多模态生成与语音默认模型」设置一个可用的「默认视频生成模型」，例如 Veo、Wan 或 Seedance。Astra 可以通过 `hoxi_video` 调用它。OpenAI [已关闭官方 Videos API](https://developers.openai.com/api/docs/guides/video-generation)，不影响独立供应商实现的兼容协议。

## 数据与限制

- 本机保存附件，`execution: client` 只把本轮随机引用写入初始请求，不调用 OpenAI Files API。只解析当前会话的附件快照或工作区 `inputs/` 下直接暂存的普通视频文件，不按模型传来的路径或 URL 读取。
- 每次请求视频元数据或片段都需要桌面单次确认，拒绝远程代批、会话记忆和无人值守审批。获准的数据会发往 OpenAI；多次读取可以覆盖整个短片，并不意味着离线分析。`store: false` 下本轮后续请求会重发先前结果及加密推理，可能增加费用。
- 工具卡仅记录读取状态，解码出的元数据、画面和音频不写入历史或压缩摘要。压缩后若仍需读取，本轮会在发往同一 OpenAI 目标的请求里恢复视频引用。新一轮如需重新检查画面请重新附加视频。
- 本轮视频源总计不超过 20 MiB，最多 8 个引用、12 次元数据和片段请求，编码后的读取结果累计不超过 16 MiB（不计重放）。每次最多 30 秒、32 帧、60 fps，输出单帧不超过 1920×1080 的像素总量。解码超时 20 秒。建议优先使用短 MP4，较大素材先裁剪。
- FFmpeg 通过受限文件描述符读取快照，限制格式、输出、像素和时间，不向子进程传递 API 凭据。这些限制不是系统级解码沙箱。

## 构建与回归

桌面端通过 `StreamTarget.SupportsClientVideoRead` 与 `hoxi-agent` 协商能力，需要 `v0.1.18` 或更高版本。旧引擎不会启用视频分析。独立构建须关闭 `go.work`，确认发布依赖能通过视频能力测试，不能只依赖本地引擎源码。

```sh
GOWORK=off go list -m github.com/hoxiai/hoxi-agent
GOWORK=off go test -race -tags oss ./internal/provider ./internal/runner -run 'Test(VideoRead|ClientVideo)'
GOWORK=off go test -race github.com/hoxiai/hoxi-agent/agent github.com/hoxiai/hoxi-agent/transport -run 'Test(ClientVideo|LocalVideo|VideoRead)'
```

引擎集成测试使用临时合成的带音轨视频和模拟 Responses 流，不需要 API 密钥。缺少解码器时媒体集成测试会跳过；不能以此证明已通过真机验收。
