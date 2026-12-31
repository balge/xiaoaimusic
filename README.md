# LX 小爱播放 · xiaoaimusic

[![镜像构建](https://github.com/balge/xiaoaimusic/actions/workflows/image.yml/badge.svg?branch=main)](https://github.com/balge/xiaoaimusic/actions/workflows/image.yml) · [GHCR 镜像](https://github.com/users/balge/packages/container/package/xiaoaimusic)

在家庭 NAS 上运行的小爱音箱点歌服务。小爱负责识别语音，NAS 负责选歌、管理每台音箱的队列，并通过局域网提供音频。手机浏览器可以点歌、切换音箱、调音量和查看播放记录。

**0.1.13 家庭试用版** · [部署与升级](docs/deploy.md) · [验收与限制](docs/acceptance.md) · [方案评审](docs/analysis.md) · [特别鸣谢](#特别鸣谢)

**0.1.13 更新**　单个候选解析上限 4.5 秒，源挂住时自动换下一候选，不再吃满起播时限；轮换/健康实测样本失败自动重试一次。

**0.1.12 更新**　新增音源健康检测：默认每 30 分钟实测当前自动轮换源（间隔可配置 5–1440 分钟），任一源测不过立即轮换，不等定时拉取。

**0.1.11 更新**　轮换实测加严：候选源须两个样本（QQ/网易云）都解析成功且音频大小与时长相符才入选，返回提示音长度音频的源会被跳过。

**0.1.10 更新**　音源轮换改为解析实测：候选源须在本机沙箱实际解析出至少一首样本曲才入选，监测站初始化成功但解析即死的源会被跳过。

**0.1.9 更新**　起播失败处理改为可选项（设置 → 起播失败时）：默认音箱语音提示「这首歌播放不了，换一首吧」，不再回退小爱原生；也可切回回退原生。

**0.1.8 更新**　音源页新增自动轮换：内置安禾音源监测站，按最新检测排名自动选取最好的音源导入，可配置每次选取数量（1–5）与拉取间隔（1–168 小时），手动添加的音源不受影响。

**0.1.7 更新**　发现点歌口令后，暂停原生播放和查歌并行执行。连续流可以提前连接，等待选曲时发送静音。遇到截断或解码故障，容器会尝试更换同歌手、同歌名的来源，从断点前约一秒继续播放。默认起播时限仍为 10 秒。

第一次使用，建议先用内置的 **2 秒测试音** 跑通浏览器和音箱，再接入自己的曲库。测试音无需添加第三方音源。仓库不包含平台歌曲、第三方音源脚本、订阅地址或小米账号凭据。

## 1. 使用 Docker 镜像部署

公开镜像 `ghcr.io/balge/xiaoaimusic:latest` 支持 **Linux amd64（x86-64）**，可在 NAS 或服务器上直接拉取，无需登录 GitHub。请确保手机和音箱都能通过局域网访问主机的 TCP 端口 `18765`。

### 创建 Compose 项目

将下面的配置保存为 `compose.yaml`。使用容器管理面板时，可以新建名为 `xiaoaimusic` 的 Compose 项目，粘贴配置并启动。已有项目请按[升级说明](#升级备份和隐私)更新，保留原有数据卷。

```yaml
services:
  xiaoaimusic:
    image: ghcr.io/balge/xiaoaimusic:latest
    platform: linux/amd64
    restart: unless-stopped
    init: true
    environment:
      TZ: Asia/Shanghai
    ports:
      - "18765:18765"
    volumes:
      - library:/data
      - keys:/keys
    read_only: true
    tmpfs:
      - /tmp:size=32m
    cap_drop: [ALL]
    security_opt:
      - no-new-privileges:true
    mem_limit: 768m
    pids_limit: 96
volumes:
  library:
  keys:
```

### 启动服务

在 `compose.yaml` 所在目录执行以下命令。首次启动时 Docker 会自动拉取镜像。

```sh
docker compose up -d
docker compose ps
docker compose logs --tail 50 xiaoaimusic
```

容器状态变为 `healthy` 后，从日志中找到 **首次设置码**。使用管理面板时直接打开容器日志即可。请勿公开设置码。

如需提前下载镜像，可执行 `docker pull ghcr.io/balge/xiaoaimusic:latest`。主机无法访问 GHCR 时，可按[离线镜像安装说明](docs/deploy.md#离线镜像安装)导入镜像。

## 2. 首次登录和网络设置

假设 NAS 的局域网 IP 为 `192.168.1.100`，请将下面示例换成自己的地址。

1. 用手机或电脑打开 `http://192.168.1.100:18765`。输入日志中最新的「首次设置码」，设置至少 8 位的管理员密码，点击「开始使用」。完成设置前重启会刷新设置码。
2. 在顶部「播放设备」选择「本机试听」，进入「点歌」，播放「音箱测试音」。听到短音说明浏览器和服务已连通。
3. 打开「设置」，按下表填写后点击「保存设置」。

| 设置项 | 示例 | 如何选择 |
| --- | --- | --- |
| 音箱取流地址 | `http://192.168.1.100:18765` | 填音箱能访问的 NAS 私网 IP 和对外端口。使用 HTTP，末尾不加斜杠。不要填 localhost、容器地址、域名或管理后台路径。 |
| 起播超时（秒） | `10` | 可填 1–120 的整数。语音接管时搜索、解析、转码、下发和等待首包共用这段时间。保存后对新请求生效，重启保留。 |
| 首选音质 | `320 kbps` | 网络较慢可选 `128 kbps`。OH2 使用 MP3，最高 320 kbps。其他机型按解码能力选择 FLAC。 |
| 允许「播放…」口令 | 默认关闭 | 要说「播放晴天」就勾选。关闭时可说「我想听晴天」或「播放歌曲晴天」。 |

如果 NAS 上的 18765 已被占用，将 Compose 的端口映射改为 `"28765:18765"`，重新运行 `docker compose up -d`。网页访问地址和「音箱取流地址」都要改为 `http://192.168.1.100:28765`。建议给 NAS 分配固定的局域网 IP。

## 3. 连接小爱音箱

1. 在「音箱」点击「扫码登录」，用绑定目标音箱的小米账号确认授权。如果列表为空，点击「刷新设备」。
2. 找到目标音箱，将「未启用」改为「观察」。对它说「我想听音箱测试音」，在「记录」检查是否出现对应口令。此时服务只记录识别结果，小爱仍可能自行回答或播放。
3. 在设备的「播放输出」中选择模式。配置方法见[选择播放输出](docs/deploy.md#选择播放输出)。确认识别正确后改为「接管」。点击「向此音箱发送测试音」并确认。**这会打断当前播放**。听到短音后，在「记录」检查「容器开始输出」或「已发送首包」。
4. 在播放器顶部切换到这台音箱，再试一次语音点歌。每台设备独立设置模式、保存队列。要停止接管可改回「观察」，要停止轮询则选择「未启用」。

「音箱」页的「模拟口令」可以跳过语音识别，直接测试当前播放设备的选曲逻辑。接管模式下提交会真的控制设备。退出网页只结束当前浏览器会话，移除小米授权请使用「音箱 → 断开账号」。

**需要主动推送时**，先在 NAS 上连接目标音箱并确认音频端点，配合 [compose.audio.yaml](compose.audio.yaml) 挂载宿主机 PulseAudio 套接字。然后在「音箱 → 播放输出 → 容器主动推送」检测并选择端点。未验证的 OH2 原生投送协议不会自动启用。HTTP 连续流需要音箱首次连接。连接正常时，切歌沿用同一条流。音箱唤醒后若关闭旧连接，容器会尝试为新口令重新连接。

## 4. 配置曲库或音源

### 方式 A · 挂载本地音乐

已有家庭曲库时，在 `compose.yaml` 的 `services.xiaoaimusic.volumes` 中保留两条原挂载，增加第三条。将左侧路径换成 NAS 上的真实绝对路径。

```yaml
    volumes:
      - library:/data
      - keys:/keys
      - "/volume1/music:/data/music:ro"
```

重新执行 `docker compose up -d`，确保容器用户 UID 1000 可读取目录和文件。当前只扫描目录第一层，支持 MP3、WAV、M4A、FLAC 和 OGG。用 `歌手 - 歌名.mp3` 命名可提高指定歌手的匹配率。在「点歌」搜索文件名中的歌名即可验证。

### 方式 B · 添加已有的授权音源

打开「音源」，填写方便识别的「音源名称」，选择来源类型，点击「添加音源」。添加成功后默认启用。

| 来源类型 | 填写内容 |
| --- | --- |
| LX 脚本文件或链接 | 选择可信的 `.js` 文件，或填写可直接下载脚本的 HTTPS 地址。链接仅在导入时下载一次，脚本升级需要重新导入。 |
| HTTP 解析服务 | 填写兼容服务的基地址，例如 `https://music.example.com`。程序会追加 `/url/{平台}/{歌曲ID}/{音质}`，服务应返回音频 URL 文本或包含 `url` 或 `data.url` 的 JSON。 |

最多添加 10 个来源，单个脚本上限 2 MiB。脚本只支持部分 LX 接口，且能发起外部请求，请仅导入可信、获授权的来源。外部请求限制为公网 IPv4 和标准 HTTP/HTTPS 端口，局域网解析地址不可用。

能搜索到歌名只说明获取了歌曲信息。请实际播放一次，再看「音源」的「解析」「已发首包」「失败」计数以及「记录」中的最终版本。命中缓存时不会重复计入原音源的首包数。

## 5. 常用口令

| 想做什么 | 可以这样说 |
| --- | --- |
| 随机歌单 | 我要听歌、放一首歌、放一首好听的歌、我想听歌、随便放一首、放首好听的 |
| 指定歌曲 | 我想听晴天、来一首天使的翅膀 |
| 指定歌手和歌曲 | 我想听周杰伦的晴天 |
| 连续听某位歌手 | 放一首周杰伦的歌、我想听安琥的歌 |
| 宽松口令 | 播放晴天（需开启「允许『播放…』口令」） |
| 控制当前播放 | 暂停、继续播放、上一首、下一首、大声一点、小声一点、停止 |

随机歌单和歌手歌单会先播放第一首，再将其余候选排到后面。每次最多五首，候选不足时按实际数量入队。会跳过测试音、重复歌名和未要求的 DJ、现场、串烧、伴奏等版本。OH2 使用连续流或主动推送时，会在首曲开始后预解析下一首的地址。地址只在内存中短暂保存，歌曲能否播放仍取决于来源。

语音只点歌名时，服务优先参考原唱标注和跨平台结果。找不到可播版本时会尝试相关或随机曲目。指定歌手后，回退限于该歌手。网页手选歌曲不会自动换歌。仅有测试音时，随机播放没有可选曲目。

### 超时后音箱会怎么处理

在「设置 → 起播超时（秒）」调整等待时间。接管新会话时，服务先尝试暂停原生播放。容器输出成功后取消倒计时，长歌不会被截断。提前用尽候选时显示「等待音箱回退」，到期后再检查音箱状态。等待期间可以停止或重新点歌。

**回退只尝试恢复音箱保留的播放会话。** 如果音箱已停止、仍指向容器地址或无法确认暂停，服务会记录原因。恢复的曲目取决于设备保留的内容。查看「记录」中的「容器起播超时」和后续结果。详见[起播和回退条件](docs/deploy.md#选版与超时)。

## 6. 常见问题

| 现象 | 先检查什么 |
| --- | --- |
| 无法拉取镜像 | 执行 `docker pull ghcr.io/balge/xiaoaimusic:latest` 查看错误。核对镜像地址、主机架构和到 GHCR 的网络连接。 |
| 升级后仍是旧版本 | 在原项目目录执行 `docker compose pull` 和 `docker compose up -d`。仅重启容器不会更新镜像。 |
| 网页能播，音箱不响 | 先向目标音箱发送测试音，检查取流地址、映射端口、NAS 防火墙、访客 Wi-Fi 和客户端隔离。 |
| 说了口令但记录为空 | 核对小米账号、设备模式和 NAS 时间。用「模拟口令」区分语音轮询与选曲问题。 |
| 测试音能响，歌曲不响 | 检查本地文件权限或音源状态，尝试 128 kbps，查看「记录」是否有解析失败。 |
| 歌手或版本不对 | 说完整的「我想听歌手的歌名」，查看「记录」的候选分数。重新点歌才会重新选版，旧队列保留原条目。 |
| 升级后又要求初始化 | 暂停操作，核对 Compose 项目名和原数据卷是否仍挂载。 |

查看最近的下发和取流日志可执行 `docker compose logs --tail 100 -f xiaoaimusic`。分享前请隐藏设置码、设备名称、内网地址和私人曲目。更多诊断见 [OH2 真机复测](docs/deploy.md#oh2-真机复测)。

## 升级、备份和隐私

升级前先停止服务，配套备份 `library` 和 `keys` 两个卷。前者挂载到 `/data`，保存数据库、队列、音源和缓存。后者挂载到 `/keys`，保存解密所需的密钥。请保留原项目名、卷、端口和曲库挂载，避免执行会删除卷的 `docker compose down -v`。

**从本地镜像切换到公开镜像**时，在原项目中将 `image` 改为 `ghcr.io/balge/xiaoaimusic:latest`，删除原有的 `pull_policy: never`。已经使用公开镜像的项目可直接在原目录更新。

```sh
docker compose pull
docker compose up -d
docker compose ps
```

**固定或回退版本**时，从 [GHCR 镜像页](https://github.com/users/balge/packages/container/package/xiaoaimusic) 选择已发布的版本号或 `sha-<完整提交号>`，替换 `image` 中的 `latest`，再执行上面的更新命令。

管理页面默认使用 HTTP，请勿直接映射到公网。实体音箱接入依赖小米云，在线搜索会发送检索词，使用 HTTP 输出时会向小米云提交供音箱取流的临时地址。

## GitHub Actions 自动构建

[镜像工作流](.github/workflows/image.yml) 与本地共用 `./build.sh`。通过 Go 测试、`go vet` 和容器健康检查后，工作流导出 Linux amd64 镜像及 Compose 文件、安装说明和 SHA256 校验清单。发布任务校验并加载同一个 tar，再推送到 GHCR。

| 触发方式 | 产物 |
| --- | --- |
| 向 `main` 提交 Pull Request | 运行构建和检查，不上传镜像 |
| 推送到 `main` | 离线包、`sha-<完整提交号>`，当前分支最新提交还会更新 `latest` |
| 推送 `vX.Y.Z` 标签 | 离线包、`sha-<完整提交号>` 和 `X.Y.Z`，保留原有 `latest` |
| 在 Actions 点击 **Run workflow** | 选择 `main` 或版本标签时按上表发布，其他分支只生成离线包 |

发布版本前同步更新根目录 `package.json`、`package-lock.json` 和 `compose.yaml` 的版本。标签必须与包版本一致。只推送到 `main` 不会生成数字版本标签。需要重新生成过期的离线包时，可手动运行工作流。

工作流使用 GitHub 内置的 `GITHUB_TOKEN`，仅发布任务申请 `packages: write`。如果你在自己的仓库启用此工作流，请将 Compose 覆盖文件中的镜像地址换成自己的地址。首次发布后，检查 **Packages → xiaoaimusic → Package settings** 中的可见性。公开仓库的镜像包也可能是私有的。如需匿名拉取，请按 [GitHub 包可见性说明](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility) 将镜像包设为 Public。

## 本地开发

需要 Go 1.26.2、Node.js 22.16 或更高的 22.x、npm 和 Docker。先构建网页再编译 Go。项目根目录执行下列命令。

```sh
npm ci --ignore-scripts
npm --prefix web ci
npm run build
go test -race ./...
go run .
```

访问 [本地播放器](http://localhost:18765)。本地运行容器播放引擎需要 FFmpeg，主动推送还需 pactl 和 pacat。开发环境的 SQLite 和密钥分别写入 data 和 keys，请勿提交。使用 `./build.sh` 构建 Linux amd64 镜像。浏览器回归脚本 `web/acceptance.mjs` 只在隔离的测试实例中运行，使用 TEST_URL 与 TEST_CODE 指定地址和初始化码，脚本会创建测试密码并改变本机试听队列。

## 特别鸣谢

感谢下列项目及其贡献者分享的设计和实践。这里列出的是方案参考，当前未引入上游代码或镜像。

| 参考项目 | 对本项目的启发 |
| --- | --- |
| [madrays/TrackFerry](https://github.com/madrays/trackferry) | 按设备切换观察与接管、回看点歌过程、确认音箱实际取流 |
| [workroom2008/trackferry](https://github.com/workroom2008/trackferry) | 把洛雪音源接入家庭播放服务 |
| [hanxi/xiaomusic](https://github.com/hanxi/xiaomusic) | 对话轮询、口令识别、局域网播放和机型兼容经验 |
| [Songloft](https://github.com/songloft-org/songloft) 与 [songloft-plugin-miot](https://github.com/songloft-org/songloft-plugin-miot) | 将音箱接入和播放服务分开设计 |
| [LX Music](https://github.com/lyswhut/lx-music-desktop) 与 [项目文档](https://github.com/lyswhut/lx-music-doc) | 自定义源协议、平台标识和歌曲元数据 |
| `lx-source` | 自建 HTTP 解析服务的接口形态 |
| [MiService](https://github.com/Yonsm/MiService/blob/main/miservice/minaservice.py) | 小米音箱的暂停、状态查询和继续播放指令 |
| [MiGPT](https://github.com/idootop/mi-gpt) 与 [MiGPT-Next](https://github.com/idootop/migpt-next) | 原生回答打断与语音播报时序 |
