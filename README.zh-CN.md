<p align="center"><img src="docs/brand/fogping-logo-light.png" alt="fogping" width="560"></p>

<p align="center">🌐 <a href="README.md">English</a> · <strong>简体中文</strong> · <a href="README.es.md">Español</a> · <a href="README.ar.md">العربية</a> · <a href="README.fr.md">Français</a> · <a href="README.ru.md">Русский</a></p>

<p align="center"><strong>一个二进制文件，画出 SmokePing 式的延迟和丢包图。</strong><br>
下载 4.5 MB，运行，打开浏览器即可。不用 Perl，不用 RRDtool，不用 Web 服务器，不用配置文件。</p>

<p align="center"><a href="https://githubflyideas.github.io/fogping/"><strong>▶ 在线演示</strong></a> · <a href="#快速开始">快速开始</a> · <a href="docs/GUIDE.md">指南</a> · <a href="docs/CLUSTER.md">集群</a></p>

<a href="https://githubflyideas.github.io/fogping/"><img src="docs/images/fogping-dashboard.png" alt="fogping 仪表盘：每个目标的延迟分布带（p10–p90、p25–p75）、中位数线、图下方的丢包条，以及时间轴上标出的抖动和丢包事件。" width="1376"></a>

<sub>在线演示，数据为模拟。每张图是一个目标：阴影带是往返时延的分布，线是中位数，下面的色条是丢包。</sub>

## 为什么用 fogping

- **看整个分布，而不只是一个平均值。** fogping 默认每分钟向每个目标发 20 个探测包，平均值正常但抖动大的链路会显示成很宽的带。
- **丢包和抖动自动标出。** 丢包突发和抖动变化会画在图上，并列在“异常”页里。
- **自带 ICMP、TCP、HTTP；** DNS、LDAP、SMTP、SSH、traceroute 以[插件](plugins/README.md)提供。
- **一个文件运行，一个文件存数据。** 历史保存在内嵌的 SQLite 文件里，最长 93 天，不用另装或另备份别的东西。
- **一页对比多个地点。** 在几个地方运行 fogping 组成[集群](docs/CLUSTER.md)，同一个目标从各地测到的结果并排显示。

| | fogping | SmokePing | Uptime Kuma | gping |
|---|---|---|---|---|
| 延迟分布随时间变化（"烟雾图"） | ✅ | ✅ | 单条线 | 只有实时 |
| 安装 | 一个二进制 | Perl、RRDtool、Web 服务器 | Node.js 或 Docker | 一个二进制 |
| Web 界面 | 内置 | CGI | 内置 | 终端 |
| 历史 | 93 天，SQLite | RRD 文件 | 数据库 | 无 |
| 多个测量点 | 内置集群 | 主/从 | — | — |
| 告警 | 暂无（[Zabbix 接口](docs/ZABBIX.md)） | ✅ | ✅ | — |

fogping 回答的是"这条链路质量怎么样、从什么时候开始变差"，而不是"它还活着吗"。如果你主要想在网站挂掉时收到告警，目前 Uptime Kuma 更合适。

## 快速开始

**第 1 步 — 下载并启动**（Linux x86-64，一条命令）：

```bash
mkdir -p ~/fogping && cd ~/fogping && curl -L https://github.com/githubflyideas/fogping/releases/download/v1.8.12/fogping-v1.8.12-linux-amd64.tar.gz | tar --no-same-owner -xz && ./fogping
```

**第 2 步 — 打开它。** 访问 <http://localhost:8518>。里面已经有一个演示目标
（`www.google.com`），所以一分钟内就会出现你的第一张图表。目前还没有登录——
任何能访问该端口的人都能查看，初次试用这样没问题。终端也会打印接下来两步
确切的命令，你可以从那里复制。

**第 3 步 — 设置登录。** 停止 fogping（Ctrl-C），然后带上用户名和密码启动。
请使用你自己的密码——`change-me` 只是示例：

```bash
./fogping user=admin passwd=change-me
```

**第 4 步 — 添加你自己的目标。** 再次停止它，并加上 `--edit`——这一个词
就允许在 Web 界面中添加、修改和删除目标：

```bash
./fogping --edit user=admin passwd=change-me
```

打开界面，点击 **✎ targets**，添加你的目标。完成后，停止它，再**不带**
`--edit` 重新启动（第 3 步的命令）：界面会变为只读，可以安全地分享。
忘记密码了？任何地方都没有存储——只需用新的 `passwd=` 重新启动即可。

或者使用 Docker（amd64 / arm64 / armv7）——同样的步骤适用；镜像名后面的
词是 fogping 自己的，所以到了相应步骤时，在末尾加上登录信息，或 `--edit`
加登录信息：

```bash
docker build -t fogping https://github.com/githubflyideas/fogping.git#main
docker run -d --name fogping --restart unless-stopped -p 8518:8518 -v fogping_data:/data fogping
```

> 第一条命令用当前源码构建镜像。Docker Hub 上的镜像已停止更新（停留在 fogping 1.5.1），请不要使用。

## 多个地点

一个 fogping 只从它所在的地方测量。要从几个地方测同一批目标，让一个 fogping
做 **leader**，其他的作为 **follower** 加入：它们拉取 leader 的目标列表，从各自
所在的位置探测，再把结果报回 leader，于是一页就能对比各个地点。3 个节点以内的
集群不需要任何额外东西；更大的集群需要[注册密钥](docs/REGISTRATION.md)。
**[怎样搭建](docs/CLUSTER.md)**。

已经在用 Zabbix？每个 fogping 也提供只读的统计接口，可以让 Zabbix 来轮询：
**[三个站点的完整示例](docs/ZABBIX.md)**。

## 正式上线

下面的内容都是现成的命令——按打印的样子复制即可（把 `change-me` 换成
你自己的密码）：

| 我想… | 运行 |
|---|---|
| 试用，无需登录 | `./fogping` |
| 要求登录 | `./fogping user=admin passwd=change-me` |
| 多个用户 | `./fogping user=alice,bob passwd=alice-pw,bob-pw` |
| 编辑目标 | `./fogping --edit user=admin passwd=change-me` |
| 保留 30 天历史（默认且最长 93 天） | `./fogping --days=30 user=admin passwd=change-me` |
| 仅监听 127.0.0.1（位于代理之后） | `./fogping --localhost` |
| 在后台运行 | `nohup ./fogping user=admin passwd=change-me >> fogping.log 2>&1 &` |
| 在（重新）启动前检查配置：参数、登录、数据、端口、插件 | `./fogping --check user=admin passwd=change-me` |
| 生成 Zabbix 令牌（文件权限 600，从不打印） | `./fogping --gen-token=zabbix.token` |
| 显示所有命令 | `./fogping --help` |

参数可以按任意顺序排列；端口始终是 8518。每次启动都会记录一份简短的安全
摘要（监听位置、登录、编辑、Zabbix、插件）；任何暴露在外的项目都会标上 `!`。

**对比：** 图表下方的 **COMPARE** 菜单会把上一时段、昨天或上周以虚线中位数
叠加显示。

**导出 / 导入目标：** ✎ targets → ⇩ export / ⇧ import… 可以把目标列表作为
JSON 文件迁移，与 pingping 共享——见[指南](docs/GUIDE.md#export-and-import)
和[格式规范](docs/targets-format.md)。

> **PING 显示 100% 丢包？** 一次性允许非特权 ICMP：
> `echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/99-fogping.conf && sudo sysctl --system`
> （TCP 目标什么都不需要。）其他选项见[指南](docs/GUIDE.md#allow-icmp-ping-without-root)。

## 更多

其他一切都在**[完整指南](docs/GUIDE.md)**中：
[使用 Zabbix 进行多点监测](docs/ZABBIX.md) ·
[Docker 详情](docs/GUIDE.md#docker) ·
[systemd 服务](docs/GUIDE.md#run-as-a-systemd-service) ·
[反向代理](docs/GUIDE.md#behind-a-reverse-proxy) ·
[管理目标](docs/GUIDE.md#managing-targets) ·
[数据与备份](docs/GUIDE.md#data-retention-and-backup) ·
[解读图表](docs/GUIDE.md#reading-the-chart) ·
[升级](docs/GUIDE.md#upgrading) ·
[故障排查](docs/GUIDE.md#troubleshooting) ·
[HTTP API](docs/API.md)（[OpenAPI 3.1](docs/openapi.yaml)） ·
[从源码构建](docs/GUIDE.md#build-from-source)

🌐 [English / 中文 / Español / Français / Português / Deutsch / Русский / 日本語 / 한국어 / Bahasa Indonesia / Tiếng Việt / العربية / हिन्दी / বাংলা / اردو / Türkçe / ไทย](docs/LANGUAGES.md)

---

友情链接：[SmokePing](https://github.com/oetiker/SmokePing) ·
姊妹项目：[pingping](https://github.com/githubflyideas/pingping)（同样的示波器，无 cgo） ·
[⭐ Star](https://github.com/githubflyideas/fogping) ·
[GitHub Sponsors](https://github.com/sponsors/githubflyideas)

许可证：Apache 2.0

## 为他人运行 fogping 服务

`--public-only`（或 `FOGPING_PUBLIC_ONLY=1`）使 fogping 仅探测公共互联网
地址。回环、私有、链路本地、运营商级 NAT、文档范围以及云元数据地址
（169.254.169.254）都会被拒绝，并按实际连接的地址检查，因此解析到私有
地址的名称、DNS 重绑定和 HTTP 重定向也会被拦截。它不能与 `--probes` 组合使用。
