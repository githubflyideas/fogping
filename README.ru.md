<p align="center"><img src="docs/brand/fogping-logo-light.png" alt="fogping" width="560"></p>

<p align="center">🌐 [English](README.md) · [简体中文](README.zh-CN.md) · [Español](README.es.md) · [العربية](README.ar.md) · [Français](README.fr.md) · **Русский**</p>

> ### Инструмент измерения сетевой задержки, похожий на SmokePing.
> **Один бинарный файл, встроенный SQLite, веб-интерфейс — просто скачайте и запустите.**
>
> *🚫 Без Perl. Без RRDtool. Без веб-сервера. Без файлов конфигурации.*

<br>

### ▶ [Попробовать живое демо (только чтение, смоделированные данные)](https://githubflyideas.github.io/fogping/)

<br>


<a href="https://githubflyideas.github.io/fogping/"><img alt="fogping — a SmokePing-like network latency tool. One binary, embedded SQLite, Web UI." src="docs/images/fogping-dashboard.png" width="1376"></a>



## Быстрый старт

**Шаг 1 — скачайте и запустите** (Linux x86-64, одна команда):

```bash
mkdir -p ~/fogping && cd ~/fogping && curl -L https://github.com/githubflyideas/fogping/releases/download/v1.8.16/fogping-v1.8.16-linux-amd64.tar.gz | tar --no-same-owner -xz && ./fogping
```

**Шаг 2 — откройте.** Перейдите на <http://localhost:8518>. Демо-цель
(`www.google.com`) уже есть, поэтому первый график появится в течение
минуты. Входа пока нет — смотреть может любой, кто может достучаться до
порта, для первого знакомства это нормально. Терминал также печатает
точные строки для следующих двух шагов, их можно скопировать оттуда.

**Шаг 3 — установите вход.** Остановите fogping (Ctrl-C) и запустите его
с именем пользователя и паролем. Выберите свой пароль — `change-me` это
только пример:

```bash
./fogping user=admin passwd=change-me
```

**Шаг 4 — добавьте свои цели.** Снова остановите его и добавьте
`--edit` — именно это одно слово разрешает добавлять, изменять и удалять
цели в веб-интерфейсе:

```bash
./fogping --edit user=admin passwd=change-me
```

Откройте интерфейс, нажмите **✎ targets**, добавьте свои. Когда
закончите, остановите его и запустите снова **без** `--edit` (строка из
шага 3): интерфейс станет доступен только для чтения, и им можно
безопасно делиться. Забыли пароль? Ничего нигде не хранится — просто
запустите снова с новым `passwd=`.

Или с Docker (amd64 / arm64 / armv7) — шаги те же; слова после имени
образа принадлежат самому fogping, поэтому, дойдя до этих шагов, добавьте
в конце вход либо `--edit` и вход:

```bash
docker build -t fogping https://github.com/githubflyideas/fogping.git#main
docker run -d --name fogping --restart unless-stopped -p 8518:8518 -v fogping_data:/data fogping
```

> Первая команда собирает образ из текущего исходного кода. Образ на Docker Hub больше не обновляется (остаётся на fogping 1.5.1); не используйте его.

## Мониторинг из нескольких точек

Один fogping измеряет из одного места. Чтобы следить за одними и теми же
сервисами **из нескольких мест**, запустите по одному fogping в каждом
месте и позвольте **Zabbix** свести их вместе — настраивать пары
ведущий/ведомый не нужно: Zabbix раз в минуту опрашивает конечную точку
статистики каждого fogping, доступную только для чтения, и занимается
агрегацией, дашбордами и оповещениями. **[Полный разобранный пример —
три площадки, каждый шаг](docs/ZABBIX.md)**.

## Запуск в работу

Всё ниже — готовые строки: копируйте как напечатано (со своим паролем
вместо `change-me`):

| Я хочу… | Запустить |
|---|---|
| Попробовать, без входа | `./fogping` |
| Требовать вход | `./fogping user=admin passwd=change-me` |
| Несколько пользователей | `./fogping user=alice,bob passwd=alice-pw,bob-pw` |
| Редактировать цели | `./fogping --edit user=admin passwd=change-me` |
| Хранить 30 дней истории (по умолчанию и максимум 93) | `./fogping --days=30 user=admin passwd=change-me` |
| Слушать только 127.0.0.1 (за прокси) | `./fogping --localhost` |
| Запустить в фоне | `nohup ./fogping user=admin passwd=change-me >> fogping.log 2>&1 &` |
| Проверить настройку перед (пере)запуском: флаги, вход, данные, порт, плагины | `./fogping --check user=admin passwd=change-me` |
| Создать токен Zabbix (режим файла 600, никогда не печатается) | `./fogping --gen-token=zabbix.token` |
| Показать все команды | `./fogping --help` |

Аргументы могут идти в любом порядке; порт всегда 8518. Каждый запуск
пишет в лог краткую сводку по безопасности (где слушает, вход,
редактирование, Zabbix, плагины); всё открытое наружу помечается `!`.

**Сравнение:** меню **COMPARE** под графиком накладывает предыдущий
период, вчера или прошлую неделю пунктирной линией медианы.

**Экспорт / импорт целей:** ✎ targets → ⇩ export / ⇧ import… переносит
список целей в виде файла JSON, общего с pingping, — см.
[руководство](docs/GUIDE.md#export-and-import) и
[спецификацию формата](docs/targets-format.md).

> **PING показывает 100% потерь?** Один раз разрешите непривилегированный ICMP:
> `echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/99-fogping.conf && sudo sysctl --system`
> (Целям TCP ничего не нужно.) Другие варианты — в [руководстве](docs/GUIDE.md#allow-icmp-ping-without-root).

## Ещё

Всё остальное находится в **[полном руководстве](docs/GUIDE.md)**:
[мониторинг из нескольких точек с Zabbix](docs/ZABBIX.md) ·
[подробности о Docker](docs/GUIDE.md#docker) ·
[служба systemd](docs/GUIDE.md#run-as-a-systemd-service) ·
[обратный прокси](docs/GUIDE.md#behind-a-reverse-proxy) ·
[управление целями](docs/GUIDE.md#managing-targets) ·
[данные и резервные копии](docs/GUIDE.md#data-retention-and-backup) ·
[чтение графика](docs/GUIDE.md#reading-the-chart) ·
[обновление](docs/GUIDE.md#upgrading) ·
[устранение неполадок](docs/GUIDE.md#troubleshooting) ·
[HTTP API](docs/API.md) ([OpenAPI 3.1](docs/openapi.yaml)) ·
[сборка из исходников](docs/GUIDE.md#build-from-source)

🌐 [English / 中文 / Español / Français / Português / Deutsch / Русский / 日本語 / 한국어 / Bahasa Indonesia / Tiếng Việt / العربية / हिन्दी / বাংলা / اردو / Türkçe / ไทย](docs/LANGUAGES.md)

---

Дружественная ссылка: [SmokePing](https://github.com/oetiker/SmokePing) ·
Родственный проект: [pingping](https://github.com/githubflyideas/pingping) (тот же осциллограф без cgo) ·
[⭐ Star](https://github.com/githubflyideas/fogping) ·
[GitHub Sponsors](https://github.com/sponsors/githubflyideas)

Лицензия: Apache 2.0

## Запуск fogping как сервиса для других людей

`--public-only` (или `FOGPING_PUBLIC_ONLY=1`) заставляет fogping проверять
только публичные адреса в интернете. Loopback, частные, link-local,
carrier-grade NAT, документационные диапазоны и адрес облачных метаданных
(169.254.169.254) отклоняются, причём проверка выполняется по адресу, к
которому действительно идёт подключение, поэтому имя, разрешающееся в
частный адрес, DNS rebinding и перенаправления HTTP тоже ловятся. Его
нельзя сочетать с `--probes`.
