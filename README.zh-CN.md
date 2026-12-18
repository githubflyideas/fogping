<p align="center"><img src="docs/brand/fogping-logo-light.png" alt="fogping" width="560"></p>

🌐 [English](README.md) · **简体中文** · [Español](README.es.md) · [العربية](README.ar.md) · [Français](README.fr.md) · [Русский](README.ru.md)

> ### 一款类似 SmokePing 的网络延迟工具。
> **单个二进制文件、内嵌 SQLite、Web 界面——下载即可运行。**
>
> *🚫 无需 Perl。无需 RRDtool。无需 Web 服务器。无需配置文件。*

<br>

### ▶ [试用在线演示（只读，模拟数据）](https://githubflyideas.github.io/fogping/)

<br>


<img width="1280" height="720" alt="fogping — 一款类似 SmokePing 的网络延迟工具。单个二进制文件、内嵌 SQLite、Web 界面。" src="docs/images/fogping-hero.gif" />



## 快速开始

**第 1 步 — 下载并启动**（Linux x86-64，一条命令）：

```bash
mkdir -p ~/fogping && cd ~/fogping && curl -L https://github.com/githubflyideas/fogping/releases/download/v1.8.15/fogping-v1.8.15-linux-amd64.tar.gz | tar --no-same-owner -xz && ./fogping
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

## 多点监测

一个 fogping 从一个地点进行测量。要**从多个地点**监测相同的服务，在每个
地点运行一个 fogping，并让 **Zabbix** 把它们汇总起来——无需配置主/从配对：
Zabbix 每分钟轮询每个 fogping 的只读统计端点，并负责聚合、仪表盘和告警。
**[一个完整的实操示例——三个站点，每一步都有](docs/ZABBIX.md)**。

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
