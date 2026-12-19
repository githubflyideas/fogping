<p align="center"><img src="docs/brand/fogping-logo-light.png" alt="fogping" width="560"></p>

🌐 [English](README.md) · [简体中文](README.zh-CN.md) · [Español](README.es.md) · [العربية](README.ar.md) · **Français** · [Русский](README.ru.md)

> ### Un outil de latence réseau dans l'esprit de SmokePing.
> **Un seul binaire, SQLite intégré, interface Web — téléchargez et lancez.**
>
> *🚫 Pas de Perl. Pas de RRDtool. Pas de serveur Web. Pas de fichiers de configuration.*

<br>

### ▶ [Essayez la démo en ligne (lecture seule, données simulées)](https://githubflyideas.github.io/fogping/)

<br>


<a href="https://githubflyideas.github.io/fogping/"><img alt="fogping — a SmokePing-like network latency tool. One binary, embedded SQLite, Web UI." src="docs/images/fogping-dashboard.png" width="1376"></a>



## Démarrage rapide

**Étape 1 — téléchargez et lancez-le** (Linux x86-64, une seule commande) :

```bash
mkdir -p ~/fogping && cd ~/fogping && curl -L https://github.com/githubflyideas/fogping/releases/download/v1.8.16/fogping-v1.8.16-linux-amd64.tar.gz | tar --no-same-owner -xz && ./fogping
```

**Étape 2 — ouvrez-le.** Allez sur <http://localhost:8518>. Une cible de
démonstration (`www.google.com`) est déjà là, votre premier graphique
apparaît donc en moins d'une minute. Il n'y a pas encore de connexion —
toute personne qui peut atteindre le port peut regarder, ce qui convient
pour un premier essai. Le terminal affiche aussi les lignes exactes des
deux étapes suivantes, vous pouvez les copier depuis là.

**Étape 3 — définissez une connexion.** Arrêtez fogping (Ctrl-C) et
relancez-le avec un nom d'utilisateur et un mot de passe. Choisissez votre
propre mot de passe — `change-me` n'est qu'un exemple :

```bash
./fogping user=admin passwd=change-me
```

**Étape 4 — ajoutez vos propres cibles.** Arrêtez-le de nouveau et ajoutez
`--edit` — ce seul mot autorise l'ajout, la modification et la suppression
de cibles dans l'interface Web :

```bash
./fogping --edit user=admin passwd=change-me
```

Ouvrez l'interface, cliquez sur **✎ targets**, ajoutez les vôtres. Quand
vous avez fini, arrêtez-le et relancez-le **sans** `--edit` (la ligne de
l'étape 3) : l'interface passe en lecture seule et peut être partagée en
toute sécurité. Mot de passe oublié ? Rien n'est stocké nulle part —
relancez simplement avec un nouveau `passwd=`.

Ou avec Docker (amd64 / arm64 / armv7) — les mêmes étapes s'appliquent ;
les mots après le nom de l'image sont ceux de fogping, ajoutez donc une
connexion, ou `--edit` et une connexion, à la fin quand vous arrivez à ces
étapes :

```bash
docker build -t fogping https://github.com/githubflyideas/fogping.git#main
docker run -d --name fogping --restart unless-stopped -p 8518:8518 -v fogping_data:/data fogping
```

> La première commande construit l’image à partir du code actuel. L’image de Docker Hub n’est plus mise à jour (elle reste à fogping 1.5.1) ; ne l’utilisez pas.

## Surveillance multipoint

Un fogping mesure depuis un seul endroit. Pour surveiller les mêmes
services **depuis plusieurs lieux**, lancez un fogping par lieu et laissez
**Zabbix** les rassembler — aucun appairage maître/esclave à configurer :
Zabbix interroge le point de terminaison de statistiques en lecture seule
de chaque fogping une fois par minute et s'occupe de l'agrégation, des
tableaux de bord et des alertes. **[Un exemple complet et détaillé —
trois sites, chaque étape](docs/ZABBIX.md)**.

## Mise en production

Tout ce qui suit est une ligne prête à l'emploi — copiez-la telle quelle
(avec votre propre mot de passe à la place de `change-me`) :

| Je veux… | Lancer |
|---|---|
| Essayer, sans connexion | `./fogping` |
| Exiger une connexion | `./fogping user=admin passwd=change-me` |
| Plusieurs utilisateurs | `./fogping user=alice,bob passwd=alice-pw,bob-pw` |
| Modifier les cibles | `./fogping --edit user=admin passwd=change-me` |
| Garder 30 jours d'historique (défaut et maximum 93) | `./fogping --days=30 user=admin passwd=change-me` |
| Écouter sur 127.0.0.1 seulement (derrière un proxy) | `./fogping --localhost` |
| Lancer en arrière-plan | `nohup ./fogping user=admin passwd=change-me >> fogping.log 2>&1 &` |
| Vérifier une installation avant de (re)démarrer : options, connexion, données, port, extensions | `./fogping --check user=admin passwd=change-me` |
| Créer un jeton Zabbix (mode fichier 600, jamais affiché) | `./fogping --gen-token=zabbix.token` |
| Afficher toutes les commandes | `./fogping --help` |

Les arguments peuvent venir dans n'importe quel ordre ; le port est
toujours 8518. Chaque démarrage journalise un bref résumé de sécurité (où
il écoute, connexion, modification, Zabbix, extensions) ; tout ce qui est
exposé est marqué `!`.

**Comparaison :** le menu **COMPARE** sous le graphique superpose la
période précédente, hier ou la semaine dernière sous forme de ligne de
médiane en pointillés.

**Exporter / importer des cibles :** ✎ targets → ⇩ export / ⇧ import…
déplace une liste de cibles sous forme de fichier JSON, partagé avec
pingping — voir [le guide](docs/GUIDE.md#export-and-import) et la
[spécification du format](docs/targets-format.md).

> **PING affiche 100 % de perte ?** Autorisez l'ICMP sans privilèges une
> fois :
> `echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/99-fogping.conf && sudo sysctl --system`
> (Les cibles TCP n'ont besoin de rien.) D'autres options sont dans le
> [guide](docs/GUIDE.md#allow-icmp-ping-without-root).

## Plus

Tout le reste se trouve dans le **[guide complet](docs/GUIDE.md)** :
[surveillance multipoint avec Zabbix](docs/ZABBIX.md) ·
[détails Docker](docs/GUIDE.md#docker) ·
[service systemd](docs/GUIDE.md#run-as-a-systemd-service) ·
[proxy inverse](docs/GUIDE.md#behind-a-reverse-proxy) ·
[gestion des cibles](docs/GUIDE.md#managing-targets) ·
[données et sauvegarde](docs/GUIDE.md#data-retention-and-backup) ·
[lire le graphique](docs/GUIDE.md#reading-the-chart) ·
[mise à niveau](docs/GUIDE.md#upgrading) ·
[dépannage](docs/GUIDE.md#troubleshooting) ·
[API HTTP](docs/API.md) ([OpenAPI 3.1](docs/openapi.yaml)) ·
[compiler depuis les sources](docs/GUIDE.md#build-from-source)

🌐 [English / 中文 / Español / Français / Português / Deutsch / Русский / 日本語 / 한국어 / Bahasa Indonesia / Tiếng Việt / العربية / हिन्दी / বাংলা / اردو / Türkçe / ไทย](docs/LANGUAGES.md)

---

Lien ami : [SmokePing](https://github.com/oetiker/SmokePing) ·
Projet frère : [pingping](https://github.com/githubflyideas/pingping) (le même oscilloscope sans cgo) ·
[⭐ Star](https://github.com/githubflyideas/fogping) ·
[GitHub Sponsors](https://github.com/sponsors/githubflyideas)

Licence : Apache 2.0

## Faire tourner fogping comme service pour d'autres personnes

`--public-only` (ou `FOGPING_PUBLIC_ONLY=1`) fait que fogping ne mesure
que les adresses Internet publiques. La boucle locale, les adresses
privées, de liaison locale, le NAT de niveau opérateur, les plages de
documentation et l'adresse de métadonnées cloud (169.254.169.254) sont
refusés, vérifiés sur l'adresse réellement connectée, de sorte qu'un nom
qui se résout en adresse privée, le DNS rebinding et les redirections
HTTP sont aussi interceptés. Il ne peut pas être combiné avec `--probes`.
