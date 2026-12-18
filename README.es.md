<p align="center"><img src="docs/brand/fogping-logo-light.png" alt="fogping" width="560"></p>

🌐 [English](README.md) · [简体中文](README.zh-CN.md) · **Español** · [العربية](README.ar.md) · [Français](README.fr.md) · [Русский](README.ru.md)

> ### Una herramienta de latencia de red al estilo de SmokePing.
> **Un solo binario, SQLite integrado, interfaz web: solo descárgala y ejecútala.**
>
> *🚫 Sin Perl. Sin RRDtool. Sin servidor web. Sin archivos de configuración.*

<br>

### ▶ [Prueba la demo en vivo (solo lectura, datos simulados)](https://githubflyideas.github.io/fogping/)

<br>


<a href="https://githubflyideas.github.io/fogping/"><img alt="fogping — una herramienta de latencia de red al estilo de SmokePing. Un solo binario, SQLite integrado, interfaz web." src="docs/images/fogping-dashboard.png" width="1376"></a>



## Inicio rápido

**Paso 1 — descárgala y arráncala** (Linux x86-64, un solo comando):

```bash
mkdir -p ~/fogping && cd ~/fogping && curl -L https://github.com/githubflyideas/fogping/releases/download/v1.8.12/fogping-v1.8.12-linux-amd64.tar.gz | tar --no-same-owner -xz && ./fogping
```

**Paso 2 — ábrela.** Ve a <http://localhost:8518>. Ya hay un objetivo de
demostración (`www.google.com`), así que tu primer gráfico aparecerá en
menos de un minuto. Todavía no hay inicio de sesión: cualquiera que pueda
llegar al puerto puede mirar, lo cual está bien para una primera prueba.
La terminal también imprime las líneas exactas para los dos pasos
siguientes, así que puedes copiarlas desde ahí.

**Paso 3 — configura un inicio de sesión.** Detén fogping (Ctrl-C) y
arráncala con un nombre de usuario y una contraseña. Elige tu propia
contraseña: `change-me` es solo un ejemplo:

```bash
./fogping user=admin passwd=change-me
```

**Paso 4 — añade tus propios objetivos.** Detenla de nuevo y añade
`--edit`: esa única palabra es la que permite añadir, cambiar y eliminar
objetivos en la interfaz web:

```bash
./fogping --edit user=admin passwd=change-me
```

Abre la interfaz, haz clic en **✎ targets** y añade los tuyos. Cuando
termines, detenla y arráncala de nuevo **sin** `--edit` (la línea del
paso 3): la interfaz se vuelve de solo lectura y segura para compartir.
¿Olvidaste la contraseña? No se guarda en ningún sitio: solo arráncala
de nuevo con un nuevo `passwd=`.

O con Docker (amd64 / arm64 / armv7): se aplican los mismos pasos; las
palabras después del nombre de la imagen son de la propia fogping, así
que añade un inicio de sesión, o `--edit` y un inicio de sesión, al final
cuando llegues a esos pasos:

```bash
docker build -t fogping https://github.com/githubflyideas/fogping.git#main
docker run -d --name fogping --restart unless-stopped -p 8518:8518 -v fogping_data:/data fogping
```

> El primer comando construye la imagen a partir del código actual. La imagen de Docker Hub ya no se actualiza (se queda en fogping 1.5.1); no la uses.

## Monitorización multipunto

Una fogping mide desde un solo lugar. Para vigilar los mismos servicios
**desde varias ubicaciones**, ejecuta una fogping por ubicación y deja que
**Zabbix** las reúna: sin emparejamiento maestro/esclavo que configurar.
Zabbix consulta el endpoint de estadísticas de solo lectura de cada
fogping una vez por minuto y se encarga de la agregación, los paneles y
las alertas. **[Un ejemplo completo y práctico: tres sitios, paso a paso](docs/ZABBIX.md)**.

## Puesta en producción

Todo lo que sigue es una línea ya preparada: cópiala tal como está
impresa (con tu propia contraseña en lugar de `change-me`):

| Quiero… | Ejecuta |
|---|---|
| Probarla, sin inicio de sesión | `./fogping` |
| Exigir un inicio de sesión | `./fogping user=admin passwd=change-me` |
| Varios usuarios | `./fogping user=alice,bob passwd=alice-pw,bob-pw` |
| Editar objetivos | `./fogping --edit user=admin passwd=change-me` |
| Conservar 30 días de historial (por defecto y máximo 93) | `./fogping --days=30 user=admin passwd=change-me` |
| Escuchar solo en 127.0.0.1 (tras un proxy) | `./fogping --localhost` |
| Ejecutarla en segundo plano | `nohup ./fogping user=admin passwd=change-me >> fogping.log 2>&1 &` |
| Comprobar una configuración antes de (re)arrancar: opciones, inicio de sesión, datos, puerto, plugins | `./fogping --check user=admin passwd=change-me` |
| Crear un token de Zabbix (archivo con modo 600, nunca se imprime) | `./fogping --gen-token=zabbix.token` |
| Mostrar todos los comandos | `./fogping --help` |

Los argumentos pueden ir en cualquier orden; el puerto es siempre 8518.
Cada arranque registra un breve resumen de seguridad (dónde escucha,
inicio de sesión, edición, Zabbix, plugins); todo lo expuesto se marca
con `!`.

**Comparar:** el menú **COMPARE** bajo el gráfico superpone el periodo
anterior, ayer o la semana pasada como una línea de mediana discontinua.

**Exportar / importar objetivos:** ✎ targets → ⇩ export / ⇧ import…
traslada una lista de objetivos como archivo JSON, compartido con
pingping; consulta [la guía](docs/GUIDE.md#export-and-import) y la
[especificación del formato](docs/targets-format.md).

> **¿PING muestra un 100% de pérdida?** Permite ICMP sin privilegios una vez:
> `echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/99-fogping.conf && sudo sysctl --system`
> (Los objetivos TCP no necesitan nada.) Hay otras opciones en la [guía](docs/GUIDE.md#allow-icmp-ping-without-root).

## Más

Todo lo demás está en la **[guía completa](docs/GUIDE.md)**:
[monitorización multipunto con Zabbix](docs/ZABBIX.md) ·
[detalles de Docker](docs/GUIDE.md#docker) ·
[servicio systemd](docs/GUIDE.md#run-as-a-systemd-service) ·
[proxy inverso](docs/GUIDE.md#behind-a-reverse-proxy) ·
[gestión de objetivos](docs/GUIDE.md#managing-targets) ·
[datos y copia de seguridad](docs/GUIDE.md#data-retention-and-backup) ·
[lectura del gráfico](docs/GUIDE.md#reading-the-chart) ·
[actualización](docs/GUIDE.md#upgrading) ·
[solución de problemas](docs/GUIDE.md#troubleshooting) ·
[API HTTP](docs/API.md) ([OpenAPI 3.1](docs/openapi.yaml)) ·
[compilar desde el código fuente](docs/GUIDE.md#build-from-source)

🌐 [English / 中文 / Español / Français / Português / Deutsch / Русский / 日本語 / 한국어 / Bahasa Indonesia / Tiếng Việt / العربية / हिन्दी / বাংলা / اردو / Türkçe / ไทย](docs/LANGUAGES.md)

---

Enlace amigo: [SmokePing](https://github.com/oetiker/SmokePing) ·
Proyecto hermano: [pingping](https://github.com/githubflyideas/pingping) (el mismo osciloscopio sin cgo) ·
[⭐ Star](https://github.com/githubflyideas/fogping) ·
[GitHub Sponsors](https://github.com/sponsors/githubflyideas)

Licencia: Apache 2.0

## Ejecutar fogping como servicio para otras personas

`--public-only` (o `FOGPING_PUBLIC_ONLY=1`) hace que fogping sondee solo
direcciones públicas de internet. Se rechazan loopback, privadas, de
enlace local, NAT de grado operador, rangos de documentación y la
dirección de metadatos de la nube (169.254.169.254), comprobándolo en la
dirección a la que realmente se conecta, de modo que un nombre que se
resuelve a una dirección privada, el DNS rebinding y las redirecciones
HTTP también quedan atrapados. No puede combinarse con `--probes`.
