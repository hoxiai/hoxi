# 生成音频契约

音乐、音效和朗读分别使用 `hoxi_music`、`hoxi_sound`、`hoxi_speech`。前两项由可选音频扩展提供，支持原生 Agent、OpenCode 插件和联编 CLI。独立开源构建保留能力识别和安全边界，不自带生成适配器；未装配时不注册这两个 CLI 命令，不访问云目录。原生会话还需使用认识这两个工具的 Agent SDK。

## 用法

在「模型」中添加自有服务商和模型，可在角色设置中分别指定默认音乐和音效模型。BYOK 基址填写 HTTPS API 根或以 `/v1` 结尾的地址；本机回环测试可用 HTTP。服务商自己的费用单独结算。使用桌面会话时，实际目的地与请求参数会在提交前展示。

```sh
hoxi music models
hoxi sound models
hoxi music generate "Quiet piano with brushed drums" --instrumental --duration 30 --out audio/intro.mp3
hoxi music generate "Acoustic pop" --model my-provider/music-3.0 --lyrics "[Verse] Morning light" --out song.mp3
hoxi sound generate "Gentle ocean waves" --loop --duration 6 --out waves.mp3
```

- 支持 Eleven Music `music_v1`、`music_v2`、`music_v2_5`（3–600 秒，可指定纯音乐）；MiniMax `music-3.0`、`music-2.6`（指定歌词或自动填词，时长由模型决定）；ElevenLabs `eleven_text_to_sound_v2`、`eleven_text_to_sound_v3`（0.5–30 秒，可循环）。取决于供应商账号实际权限。不能同时指定纯音乐和歌词，也不能同时指定歌词和时长。其他名称如 Suno 和 Udio 仅分类，不当作已接入模型。
- 默认仅选已配置且有适配器的模型，显式选择和固定的默认模型不匹配时不会静默换渠道。`--cloud` 使用扩展提供的候选项而不是 BYOK，`models --cloud` 列出适配器支持的候选项，不代表账号已开通。云端执行需登录并指定 `--session <当前会话ID>` 和正确的 `--dir`。例如 `hoxi music generate "Piano" --cloud --session ses_example --duration 20 --instrumental`。桌面逐次确认预估积分，实际费用可能不同。报价只发送端点标识。未装配、离线、未登录、缺少报价或拒绝授权时不提交云端生成。
- 会话中未指定输出路径时交付可播放、下载的附件；无会话 BYOK 命令默认在工作目录生成新文件。`outputPath` 只能是工作区内全新的 `.mp3` 相对路径。若生成后目标被占用，仍可从合法会话的附件下载。停止会话会取消本地等待和传输，无法保证撤销已提交给服务商的任务或费用；遇到超时或不确定的回执请先核对服务商记录，不要盲目重试。

## 本机协议

`GET /api/hoxi/media/capabilities` 返回 `audioGeneration`、`slots.music`、`slots.sound` 和可选的 `cloudAudioModels`。角色键为 `musicModel`、`soundModel`。`POST /api/hoxi/media/music` 和 `POST /api/hoxi/media/sound` 仅限本机，使用查询参数 `directory`、`sessionID` 绑定目录和会话；不通过远程隧道或应用桥开放。请求体为 `prompt`、可选 `outputPath`、`modelID`、`providerID`、`durationSeconds`、`cloud`，音乐另有 `instrumental`、`lyrics`，音效另有 `loop`。

仅将已验证的 MP3（上限 32 MiB）保存到本机。`audios` 返回路径或附件 URL，`mediaAttachments` 供时间线播放，不将音频二进制或供应商临时链接注入模型历史。云端执行需站点的供应商目录、报价与执行端点同步支持，禁止通过通用云工具绕过桌面确认。
