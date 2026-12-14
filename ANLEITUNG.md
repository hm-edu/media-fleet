# fleet: Anleitung

Diese Anleitung führt dich vom ersten Start bis zum ersten selbst aufgenommenen Router. Sie gilt für Windows, macOS und Linux. Hintergründe (warum etwas so gebaut ist, was auf solchen Routern schiefgeht) stehen in der englischen [README.md](README.md).

Wozu das Ganze: Die Bildschirme auf den Rollwagen und die Präsentations- und Konferenzsysteme (ClickShare, Poly) haben nur einen LAN-Anschluss, und eine Netzwerkdose ist nicht überall in Reichweite. Deshalb sitzt auf jedem Wagen ein kleiner Router, der die Geräte ins WLAN bringt. Die Geräte bekommen dabei ihre Adressen direkt aus dem vorhandenen Netz und verschwinden nicht hinter dem Router. So erreichst du sie von deinem Arbeitsplatz aus, um sie einzurichten oder zu aktualisieren.

Kurz zum Aufbau: Jeder Router hängt als WLAN-Client in einem vorhandenen Netz und reicht dieses Netz per relayd an seine LAN-Ports durch. Verwaltet wird er über Tailscale SSH. Fällt Tailscale aus, kommst du über einen Sprungrechner (Jump-Host) mit deinem eigenen SSH-Schlüssel auf den Router. Alles läuft über ein einziges Programm: `fleet`.

Alles, was zu eurer Flotte gehört (Namen, Jump-Host, WLAN, vertraute Schlüssel), steht im **Site-Ordner**. Im Programm selbst und im Firmware-Image steht davon nichts.

## 1. Einrichten

### Was du brauchst

- **Tailscale**, angemeldet im Tailnet der Router. Dein Konto braucht Tailscale-SSH-Zugriff auf die Router und auf den Jump-Host.
- **`fleet`** und den **Site-Ordner** eurer Flotte. Beides bekommst du von der Person, die die Router betreut, am einfachsten als einen Ordner: `fleet.exe` (oder `fleet`) und daneben `site`.

Mehr nicht. Docker, ssh oder Python brauchst du nicht.

### Starten

- **Windows:** Doppelklick auf `fleet.exe`. Beim ersten Start warnt Windows vor dem unbekannten Programm: „Weitere Informationen“, dann „Trotzdem ausführen“.
- **macOS, Linux:** im Terminal `./fleet`.

Ohne weitere Angaben zeigt `fleet` ein Menü. Mit den Pfeiltasten wählen, mit Enter bestätigen. Jeder Menüpunkt ist auch ein Befehl, zum Beispiel `fleet status`.

### Deinen Schlüssel eintragen lassen

Die Router vertrauen genau den Schlüsseln aus `site/authorized_keys`. Auf dem Jump-Host liegt kein Schlüssel für die Router; dein eigener wird durch ihn hindurch verwendet und verlässt deinen Rechner nie.

1. Menü „Show my SSH key“ oder `fleet key`. Hast du noch keinen Schlüssel, legt `fleet` einen an. Angezeigt wird eine Zeile, die mit `ssh-ed25519` beginnt.
2. Schick diese Zeile an die Person, die die Router betreut. Sie trägt sie in `site/authorized_keys` ein und verteilt sie mit `fleet harden all`, ohne Neustart der Router.
3. Danach bekommst du den aktualisierten Site-Ordner zurück, oder ihr teilt ihn über ein privates Repository.

Heißt dein Schlüssel nicht `~/.ssh/id_ed25519`, lege im Site-Ordner eine Datei `fleet.local.yaml` an. Sie wird nicht geteilt:

```yaml
ssh_key: ~/.ssh/mein_schluessel
```

Hat der Schlüssel eine Passphrase, nimmt `fleet` ihn aus dem ssh-agent oder fragt danach.

### Prüfen

Menü „Check this computer and my access“ oder:

```sh
fleet doctor
```

`doctor` ändert nichts. Es prüft Site-Ordner, Tailnet, Schlüssel und Firmware und schreibt unter jede Zeile mit `FAILED`, was zu tun ist. So sieht es aus, wenn alles passt:

```
== fleet v1.0.0 on windows/amd64
  site directory                    ok  (site)
  settings (fleet.yaml)             ok  (routers router-*, jump host jumphost)
  keys the routers trust            ok  (3 in authorized_keys)

== tailnet (everything but build)
  tailscale                         ok  (logged in)
  routers on the tailnet            ok  (10 of 14 online)
  jump host jumphost                ok  (root@100.64.0.1)

== your key (fallback path, upgrade, provision)
  private key                       ok  (C:\Users\du\.ssh\id_ed25519)
  listed in authorized_keys         ok
  a router accepts it via jumphost  ok  (router-1)

== firmware (upgrade, provision --flash)
  relayd package                    ok  (patched, sha256 d043479a2da0)
  image for OpenWrt 25.12.6         is downloaded on first use  (https://github.com/…)

all good.
```

## 2. Alltag

```sh
fleet status                # Version, Tailscale, Uhr, relayd, Kit, Weg über den Jump-Host
fleet upgrade --check 5     # Upgrade proben: alle Schritte bis vor das Flashen
fleet upgrade 5             # einen Router flashen und prüfen
fleet upgrade all           # alle, einer nach dem anderen; hält beim ersten Problem an
fleet harden all            # Kit, Einstellungen und Schlüssel verteilen: kein Flashen, kein Neustart
fleet packages              # wöchentliche Paket-Updates: Zeitplan, letzter Lauf, was ansteht
fleet ssh 5                 # Shell über Tailscale SSH
fleet jump 5                # Shell über den Jump-Host mit deinem Schlüssel
```

Router gibst du als Nummer an (`5` steht für `<Präfix>5`), mit vollem Namen oder als `all`.

Bei einem Upgrade sind die Geräte hinter dem Router zwei bis drei Minuten offline. Vor dem Flashen wird geprüft, dass der Weg über den Jump-Host funktioniert, und eine Sicherung der Konfiguration nach `site/backups/` geholt. **Dieser Ordner enthält WLAN- und Tailscale-Schlüssel**: nicht weitergeben, nicht einchecken.

Das Firmware-Image lädt `fleet` beim ersten Upgrade selbst herunter, passend zu seiner eigenen Version, und prüft die Prüfsumme. Eine neue OpenWrt-Version kommt also mit einer neuen Version von `fleet`: neue `fleet.exe` in den Ordner legen, zuerst einen Router aktualisieren, dann den Rest.

## 3. Neuen Router aufnehmen

### Vorher bereitlegen

- eine freie Nummer, z. B. 15. Der Name `<Präfix>15` darf im Tailnet noch nicht existieren. Eine alte, abgeschaltete Maschine gleichen Namens muss vorher in der Tailscale-Verwaltung gelöscht werden.
- den WLAN-Schlüssel für die MAC-Adresse des Routers. Die MAC zeigt dir `fleet` an, bevor es etwas ändert. Du kannst sie also in dem Moment im Netz registrieren.
- ein Root-Passwort für den Router (mindestens 8 Zeichen).
- für Tailscale einen Browser für den Anmelde-Link oder einen Auth-Key in einer Datei. Wer den Router anmeldet, muss die Tags aus `fleet.yaml` (`provision.tailscale_tags`) vergeben dürfen.

### Ablauf

1. **OpenWrt muss schon laufen.** Hat der Router noch die Firmware des Herstellers: in dessen Weboberfläche das Image aus `site/image/` als lokales Upgrade hochladen, „Einstellungen behalten“ aus. (Liegt dort noch kein Image: einmal `fleet upgrade --check <Nummer eines vorhandenen Routers>` lädt es herunter.)
2. **Verkabeln.** Deinen Rechner an einen LAN-Port des Routers hängen. Du bekommst per DHCP eine Adresse aus `192.168.1.0/24`. Steht deine Netzwerkkarte nicht auf DHCP, gib ihr `192.168.1.2/24`.
3. **Aufnehmen:** Menü „Set up a new router“ oder

```sh
fleet provision 15 --flash
```

`fleet`

- meldet sich auf `192.168.1.1` an und prüft, dass es wirklich das richtige Gerät ist,
- spielt mit `--flash` zuerst das Fleet-Image auf, wenn der Router etwas anderes fährt,
- zeigt die 5-GHz-MAC und fragt nach dem WLAN-Schlüssel und, falls noch keines gesetzt ist, nach dem Root-Passwort,
- setzt den Namen und richtet die WLAN-Verbindung mit fest eingetragener MAC ein,
- wartet auf die Verbindung und eine richtige Uhrzeit und meldet den Router dann im Tailnet an (ohne `--authkey-file` erscheint ein Anmelde-Link),
- prüft, dass der Router über Tailscale antwortet. Erst dann entfernt es die LAN-Adresse, schaltet auf Relay-Betrieb und startet neu,
- führt zum Schluss dieselben Prüfungen aus wie nach einem Upgrade, einschließlich Anmeldung über den Jump-Host.

Bleibt es vor dem letzten Schritt stehen, antwortet der Router weiter auf `192.168.1.1`. Ursache beheben, dasselbe noch einmal ausführen.

Zum Abschluss ein Gerät an den Router stecken und prüfen, dass es eine Adresse aus dem Netz hinter dem WLAN bekommt.

### Optionen

| Option | Bedeutung |
|---|---|
| `--flash` | spielt zuerst das Image auf, wenn der Router etwas anderes als das aktuelle Fleet-Image fährt |
| `--mac aa:bb:…` | andere MAC für die WLAN-Verbindung verwenden als die eigene des Routers |
| `--psk-file DATEI` | WLAN-Schlüssel aus einer Datei statt per Eingabe |
| `--password-file DATEI` | Root-Passwort aus einer Datei |
| `--authkey-file DATEI` | Tailscale-Auth-Key aus einer Datei statt Anmelde-Link |
| `--tags tag:a,tag:b` | andere Tailscale-Tags als in `fleet.yaml` |
| `--host IP` | Router hat nicht die Adresse `192.168.1.1` |
| `--force` | weitermachen, obwohl der Name im Tailnet schon existiert |

Schlüssel und Passwörter gehören nie auf die Kommandozeile, nur in Dateien oder in die Eingabeaufforderung.

## 4. Für die Person, die die Flotte betreut

### Site-Ordner anlegen

```sh
fleet init        # legt ./site mit fleet.yaml und authorized_keys an
```

`fleet.yaml` ausfüllen; jede Einstellung ist dort erklärt. Den Ordner in einem **privaten** Repository halten. `backups/`, `image/` und `logs/` sind darin schon von Git ausgenommen.

### Einstellungen und Schlüssel verteilen

Alles unter `router:` in `fleet.yaml` gilt für alle Router: Zeitserver, WLAN-Ländercode (`wifi_country`), IPv6 für die Geräte hinter dem Router (`lan_ipv6`: `relay` oder `off`), Pakete, die sich die Router selbst aktualisieren. Nach einer Änderung dort oder in `authorized_keys`:

```sh
fleet harden all
```

Ändert sich dabei etwas am Netz, stellt der Router das im Hintergrund um und ist dafür etwa 15 Sekunden offline. Kommt die WLAN-Verbindung danach nicht wieder, nimmt er die Änderung selbst zurück; `fleet status` zeigt dann `NETWORK-SETTINGS-ROLLED-BACK`.

Schlüssel werden auf den Routern nur hinzugefügt. Um einen zu entziehen, die Zeile zusätzlich auf den Routern aus `/etc/dropbear/authorized_keys` löschen.

### Ordner für Kolleginnen und Kollegen unter Windows

```sh
make handout      # ergibt dist/fleet-windows.zip
```

Das Archiv enthält `fleet.exe`, den Site-Ordner (Einstellungen, vertraute Schlüssel, Routerliste, **nie** die Sicherungen) und eine Kurzanleitung. Mit `make handout FLEET_EXE=<heruntergeladene fleet-windows-amd64.exe>` kommt statt eines selbst gebauten Programms das veröffentlichte hinein.

### Image selbst bauen

Nur nötig, wenn du `fleet` aus dem Quelltext baust, etwa für eine neue OpenWrt-Version oder ein anderes Gerät. Braucht Docker oder podman.

```sh
make build && ./fleet build
```

Am Ende steht `IMAGE CHECK OK` und der Pfad des Images in `site/image/`. Für eine neue OpenWrt-Version: `openwrt.version` in `image/firmware.yaml` ändern, `fleet build` (übersetzt auch relayd neu, etwa fünf Minuten), das neue Paket in `image/relayd/` committen, zuerst einen Router aktualisieren. Veröffentlicht wird von selbst: jeden Montag, wenn es seit der letzten Version Commits gab, und sofort nach einem Sicherheits-Update. GitHub baut dann Programm und Image. Renovate öffnet einen Pull Request, sobald es eine neue OpenWrt-Version gibt.

## 5. Wenn etwas nicht klappt

| Meldung oder Symptom | Was tun |
|---|---|
| `no site directory found` | `fleet` findet den Site-Ordner nicht. Er muss `site` heißen und neben dem Programm liegen, oder du gibst ihn mit `--site` an. |
| `no <Präfix>* machine visible` | Tailscale läuft nicht oder ist im falschen Tailnet angemeldet. `fleet doctor`. |
| `your key … does not exist` | `fleet key` legt einen Schlüssel an. |
| `cannot download …` | Kein Internet, oder zu dieser Version von `fleet` gibt es kein veröffentlichtes Image. |
| `no SSH login as root@192.168.1.1` | Kabel am LAN-Port? Läuft auf dem Router OpenWrt? Hat er schon ein Root-Passwort, muss er deinen Schlüssel kennen. |
| `… already exists on the tailnet` | Alte Maschine in der Tailscale-Verwaltung löschen, dann noch einmal. |
| Router nicht mehr im Tailnet | `fleet jump <Nummer>` geht über den Jump-Host. Kennt der Router deinen Schlüssel noch nicht: `fleet adopt <Adresse>` fragt einmal nach seinem Root-Passwort und installiert Kit und Schlüssel. |
| `fallback via … FAILED` beim Upgrade | Es wird nicht geflasht, solange es keinen zweiten Weg auf den Router gibt. Schlüssel prüfen (`fleet doctor`), `fleet harden <Nummer>`. |
| `cannot talk to the docker daemon` (nur `build`) | macOS: OrbStack oder Docker Desktop starten. Linux: `sudo systemctl start docker`, Benutzer in die Gruppe `docker`. |
| `relayd build failed` (nur `build`) | Die letzten Zeilen stehen auf dem Bildschirm, das ganze Protokoll in `relayd-build.log` im Image-Ordner. Meist passt ein Patch nicht mehr zum Quelltext. |
