# printagent : installation sur Linux, Raspberry Pi et macOS

printagent relève les compteurs et les niveaux de consommables des imprimantes du réseau en SNMP, et les envoie à la plateforme de suivi du parc (son adresse vous est donnée avec le jeton de l'agent). Il tourne en service (systemd sous Linux, launchd sous macOS) et redémarre seul.

| Système | Fichier |
|---|---|
| Linux 64 bits | `printagent-linux-amd64` |
| Raspberry Pi OS 64 bits (Pi 3, 4, 5) | `printagent-linux-arm64` |
| Raspberry Pi OS 32 bits (tous les Raspberry Pi) | `printagent-linux-arm` |
| macOS (Apple Silicon) | `printagent-darwin-arm64` |
| macOS (Intel) | `printagent-darwin-amd64` |

Téléchargement : [dernière version](https://github.com/printhub-app/printagent/releases/latest), avec les empreintes dans `SHA256SUMS`. Sur un Raspberry Pi, `dpkg --print-architecture` indique `arm64` ou `armhf` (prendre alors `printagent-linux-arm`).

## Prérequis

- Une machine allumée en permanence, sur le réseau des imprimantes. Sous Linux, une distribution avec systemd (Debian, Ubuntu, Raspberry Pi OS, etc.).
- Un compte qui peut utiliser `sudo`.
- Le **jeton de l'agent** (`pha_…`), transmis à part.
- Réseau, en sortie uniquement : SNMP (UDP 161) vers les imprimantes, HTTPS (TCP 443) vers la plateforme. Aucun port à ouvrir en entrée.

## 1. Préparer

Dans un terminal, dans le dossier où le fichier a été téléchargé (exemple avec Linux 64 bits ; adapter le nom du fichier) :

```sh
shasum -a 256 printagent-linux-amd64   # doit donner l'empreinte de SHA256SUMS (sha256sum sous Linux)
chmod +x printagent-linux-amd64
```

Sous macOS, le programme n'est pas encore signé : retirer la marque de téléchargement, sinon macOS refuse de le lancer.

```sh
xattr -d com.apple.quarantine printagent-darwin-arm64
```

## 2. Installer avec l'assistant

```sh
sudo ./printagent-linux-amd64 setup
```

L'assistant pose quatre questions :

1. **Adresse de la plateforme**, par exemple `https://plateforme.exemple.fr` (le `https://` peut être omis).
2. **Jeton de l'agent** : collez-le puis Entrée. Rien ne s'affiche pendant la saisie ; l'assistant indique ensuite le nombre de caractères reçus. Il essaie aussitôt la connexion : si le jeton est refusé, il le redemande ; si la plateforme ne répond pas, il propose de réessayer, de corriger l'adresse ou le jeton, de passer par un proxy, ou de continuer quand même.
3. **Plages d'adresses** où chercher les imprimantes, séparées par des virgules ou des espaces (`192.168.10.0/24, 192.168.11.0/24`). Entrée seule : le réseau local de la machine, que l'assistant affiche.
4. **Communauté SNMP** : Entrée pour garder `public`.

Un récapitulatif s'affiche ; Entrée lance l'installation. L'assistant suit ensuite le premier passage de l'agent, avec une barre de progression (adresses interrogées, imprimantes trouvées, relevés envoyés), et se termine par « Tout fonctionne » ou par ce qu'il faut corriger. Ctrl+C ou Entrée arrêtent le suivi sans arrêter l'agent. Le programme est copié dans `/usr/local/bin/printagent`. La configuration et le jeton vont dans `/etc/printagent` sous Linux, dans `/Library/Application Support/printagent` sous macOS, lisibles par root seul.

## 3. Vérifier

```sh
sudo printagent service status
```

Le journal est dans `/var/lib/printagent/printagent.log` sous Linux (aussi `journalctl -u printagent`), dans `/Library/Application Support/printagent/printagent.log` sous macOS. L'agent apparaît dans la plateforme, page **Agents**, dès l'essai de connexion ; le premier relevé part une à deux minutes après le démarrage.

## 4. Changer un réglage, mettre à jour

Relancez l'assistant, avec le programme installé ou une nouvelle version :

```sh
sudo printagent setup
```

Le service étant déjà installé, il affiche son état, la version installée et les réglages, puis propose de changer l'adresse de la plateforme (Entrée à la question du jeton garde le jeton actuel), le jeton, les plages ou la communauté, de mettre à jour le service avec ce programme s'il s'agit d'une autre version, ou de le désinstaller. Chaque changement est enregistré et le service redémarre ; rien n'est réinstallé. L'agent relit aussitôt les imprimantes qu'il connaît, sans refaire toute la recherche.

Sans questions, pour un script :

```sh
sudo printagent service configure -server https://plateforme.exemple.fr   # adresse
sudo printagent service configure 192.168.10.0/24 192.168.11.0/24         # plages
sudo printagent service configure -local -community interne               # réseau local, communauté
sudo ./printagent-linux-amd64 service update                              # mise à jour avec le nouveau fichier
```

Un nouveau jeton se donne par la variable `PRINTAGENT_TOKEN` (`sudo PRINTAGENT_TOKEN=… printagent service configure`) ou par `-token-file`, jamais en option.

## Installer en ligne de commande

```sh
read -rs PRINTAGENT_TOKEN && export PRINTAGENT_TOKEN
sudo --preserve-env=PRINTAGENT_TOKEN ./printagent-linux-amd64 service install -server https://plateforme.exemple.fr 192.168.10.0/24
unset PRINTAGENT_TOKEN
```

Les options (`-exclude`, `-community`, `-proxy`, SNMPv3, intervalles) sont détaillées par `printagent service -h` et dans le [README](../README.md).

## Désinstaller

```sh
sudo printagent service uninstall
```

Les fichiers de configuration et les relevés restent ; les supprimer à la main si besoin.
