<p align="center"><img src="docs/brand/fogping-logo-light.png" alt="fogping" width="560"></p>

🌐 [English](README.md) · [简体中文](README.zh-CN.md) · [Español](README.es.md) · **العربية** · [Français](README.fr.md) · [Русский](README.ru.md)

<div dir="rtl">

> ### أداة لقياس زمن استجابة الشبكة على غرار SmokePing.
> **ملف تنفيذي واحد، SQLite مدمج، واجهة ويب — نزّله وشغّله فقط.**
>
> *🚫 لا Perl. لا RRDtool. لا خادم ويب. لا ملفات إعدادات.*

<br>

### ▶ [جرّب العرض الحي (للقراءة فقط، بيانات محاكاة)](https://githubflyideas.github.io/fogping/)

<br>

<a href="https://githubflyideas.github.io/fogping/"><img alt="fogping — a SmokePing-like network latency tool. One binary, embedded SQLite, Web UI." src="docs/images/fogping-dashboard.png" width="1376"></a>

## البدء السريع

**الخطوة 1 — نزّله وشغّله** (Linux x86-64، بأمر واحد):

```bash
mkdir -p ~/fogping && cd ~/fogping && curl -L https://github.com/githubflyideas/fogping/releases/download/v1.8.16/fogping-v1.8.16-linux-amd64.tar.gz | tar --no-same-owner -xz && ./fogping
```

**الخطوة 2 — افتحه.** اذهب إلى <http://localhost:8518>. يوجد هدف تجريبي
(`www.google.com`) جاهز أصلًا، لذا يظهر أول رسم بياني خلال دقيقة. لا يوجد
تسجيل دخول بعد — أي شخص يصل إلى المنفذ يستطيع المشاهدة، وهذا مناسب
لتجربة أولى. كما تطبع الطرفية الأسطر الدقيقة للخطوتين التاليتين، فيمكنك
نسخها من هناك.

**الخطوة 3 — عيّن تسجيل دخول.** أوقف fogping بـ Ctrl-C وشغّله باسم
مستخدم وكلمة مرور. اختر كلمة مرورك الخاصة — `change-me` مجرد مثال:

```bash
./fogping user=admin passwd=change-me
```

**الخطوة 4 — أضف أهدافك الخاصة.** أوقفه مجددًا وأضف `--edit` — هذه
الكلمة الواحدة هي ما يسمح بإضافة الأهداف وتغييرها وحذفها في واجهة الويب:

```bash
./fogping --edit user=admin passwd=change-me
```

افتح الواجهة، انقر **✎ targets**، وأضف أهدافك. وعند الانتهاء، أوقفه
وشغّله مجددًا **بدون** `--edit` (سطر الخطوة 3): تصبح الواجهة للقراءة
فقط وآمنة للمشاركة. نسيت كلمة المرور؟ لا يُحفظ شيء في أي مكان — شغّله
مجددًا بـ `passwd=` جديد فقط.

أو باستخدام Docker (amd64 / arm64 / armv7) — تنطبق الخطوات نفسها؛
الكلمات بعد اسم الصورة هي كلمات fogping نفسه، لذا أضف تسجيل دخول، أو
`--edit` وتسجيل دخول، في النهاية عند وصولك إلى تلك الخطوات:

```bash
docker build -t fogping https://github.com/githubflyideas/fogping.git#main
docker run -d --name fogping --restart unless-stopped -p 8518:8518 -v fogping_data:/data fogping
```

> يبني الأمر الأول الصورة من الشيفرة الحالية. لم تعد صورة Docker Hub تُحدَّث (تبقى على fogping 1.5.1)، فلا تستخدمها.

## المراقبة متعددة النقاط

fogping واحد يقيس من مكان واحد. لمراقبة الخدمات نفسها **من عدة
مواقع**، شغّل fogping واحدًا لكل موقع ودع **Zabbix** يجمعها — دون أي
إقران رئيسي/تابع لضبطه: يستعلم Zabbix نقطة نهاية الإحصاءات للقراءة فقط
في كل fogping مرة كل دقيقة ويتولى التجميع ولوحات المعلومات والتنبيه.
**[مثال كامل مفصّل — ثلاثة مواقع، كل خطوة](docs/ZABBIX.md)**.

## التشغيل الفعلي

كل ما يلي سطر جاهز — انسخه كما هو مطبوع (مع كلمة مرورك بدل
`change-me`):

| أريد أن… | شغّل |
|---|---|
| أجرّب، دون تسجيل دخول | `./fogping` |
| أفرض تسجيل دخول | `./fogping user=admin passwd=change-me` |
| عدة مستخدمين | `./fogping user=alice,bob passwd=alice-pw,bob-pw` |
| أحرّر الأهداف | `./fogping --edit user=admin passwd=change-me` |
| أحتفظ بـ 30 يومًا من السجل (الافتراضي والأقصى 93) | `./fogping --days=30 user=admin passwd=change-me` |
| أستمع على 127.0.0.1 فقط (خلف وكيل) | `./fogping --localhost` |
| أشغّله في الخلفية | `nohup ./fogping user=admin passwd=change-me >> fogping.log 2>&1 &` |
| أتحقق من إعداد قبل (إعادة) التشغيل: الخيارات، تسجيل الدخول، البيانات، المنفذ، الإضافات | `./fogping --check user=admin passwd=change-me` |
| أنشئ رمز Zabbix (وضع الملف 600، لا يُطبع أبدًا) | `./fogping --gen-token=zabbix.token` |
| أعرض كل الأوامر | `./fogping --help` |

يمكن أن تأتي الوسائط بأي ترتيب؛ والمنفذ دائمًا 8518. كل تشغيل يسجّل
ملخص أمان قصيرًا (أين يستمع، تسجيل الدخول، التحرير، Zabbix،
الإضافات)؛ وأي شيء مكشوف يُعلَّم بـ `!`.

**المقارنة:** قائمة **COMPARE** أسفل الرسم البياني تُركّب الفترة
السابقة أو أمس أو الأسبوع الماضي كخط وسيط متقطع.

**تصدير / استيراد الأهداف:** ✎ targets ← ⇩ export / ⇧ import… ينقل
قائمة أهداف كملف JSON، مشترك مع pingping — انظر
[الدليل](docs/GUIDE.md#export-and-import) و
[مواصفة الصيغة](docs/targets-format.md).

> **PING يظهر فقدًا بنسبة 100%؟** اسمح بـ ICMP دون امتيازات مرة واحدة:
> `echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/99-fogping.conf && sudo sysctl --system`
> (أهداف TCP لا تحتاج شيئًا.) خيارات أخرى في
> [الدليل](docs/GUIDE.md#allow-icmp-ping-without-root).

## المزيد

كل ما عدا ذلك موجود في **[الدليل الكامل](docs/GUIDE.md)**:
[المراقبة متعددة النقاط مع Zabbix](docs/ZABBIX.md) ·
[تفاصيل Docker](docs/GUIDE.md#docker) ·
[خدمة systemd](docs/GUIDE.md#run-as-a-systemd-service) ·
[الوكيل العكسي](docs/GUIDE.md#behind-a-reverse-proxy) ·
[إدارة الأهداف](docs/GUIDE.md#managing-targets) ·
[البيانات والنسخ الاحتياطي](docs/GUIDE.md#data-retention-and-backup) ·
[قراءة الرسم البياني](docs/GUIDE.md#reading-the-chart) ·
[الترقية](docs/GUIDE.md#upgrading) ·
[استكشاف الأخطاء](docs/GUIDE.md#troubleshooting) ·
[واجهة HTTP API](docs/API.md) ([OpenAPI 3.1](docs/openapi.yaml)) ·
[البناء من المصدر](docs/GUIDE.md#build-from-source)

🌐 [English / 中文 / Español / Français / Português / Deutsch / Русский / 日本語 / 한국어 / Bahasa Indonesia / Tiếng Việt / العربية / हिन्दी / বাংলা / اردو / Türkçe / ไทย](docs/LANGUAGES.md)

---

رابط صديق: [SmokePing](https://github.com/oetiker/SmokePing) ·
مشروع شقيق: [pingping](https://github.com/githubflyideas/pingping) (راسم الاهتزاز نفسه دون cgo) ·
[⭐ Star](https://github.com/githubflyideas/fogping) ·
[GitHub Sponsors](https://github.com/sponsors/githubflyideas)

الترخيص: Apache 2.0

## تشغيل fogping كخدمة لأشخاص آخرين

`--public-only` (أو `FOGPING_PUBLIC_ONLY=1`) يجعل fogping يقيس عناوين
الإنترنت العامة فقط. تُرفض عناوين الاسترجاع والخاصة والمحلية الرابط
وNAT على مستوى المشغّل ونطاقات التوثيق وعنوان بيانات السحابة الوصفية
(169.254.169.254)، ويُتحقق من العنوان المتصل به فعليًا، فيُكشف أيضًا
اسمٌ يُحسم إلى عنوان خاص وإعادة ربط DNS وإعادات توجيه HTTP. ولا يمكن
جمعه مع `--probes`.

</div>
