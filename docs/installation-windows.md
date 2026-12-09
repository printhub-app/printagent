# printagent : installation sur Windows

printagent relève les compteurs et les niveaux de consommables des imprimantes du réseau en SNMP, et les envoie à la plateforme de suivi du parc (son adresse vous est donnée avec le jeton de l'agent). Il tourne en service Windows, sans fenêtre, et redémarre seul.

| | |
|---|---|
| Téléchargement | [dernière version](https://github.com/printhub-app/printagent/releases/latest) |
| Fichier | `printagent-windows-amd64.exe` |
| Empreinte | dans `SHA256SUMS`, à côté de l'exe sur la page de la version |

Linux, Raspberry Pi et macOS : [installation-linux-macos.md](installation-linux-macos.md).

## Prérequis

- Une machine Windows allumée en permanence, sur le réseau des imprimantes.
- Un compte **administrateur** de la machine (Windows le demande au lancement).
- Le **jeton de l'agent** (`pha_…`), transmis à part.
- Réseau, en sortie uniquement :

| Usage | Vers | Protocole | Port |
|---|---|---|---|
| Interroger les imprimantes | Imprimantes | SNMP (UDP) | 161 |
| Envoyer les relevés à la plateforme | `plateforme.exemple.fr` | HTTPS (TCP) | 443 |

Aucun port à ouvrir en entrée.

## 1. Préparer

Le programme n'est pas encore signé : le navigateur peut signaler un fichier « rarement téléchargé » (choisir *Conserver*), et Windows un « éditeur inconnu » ou SmartScreen « Windows a protégé votre ordinateur » (cliquer sur *Informations complémentaires*, puis *Exécuter quand même*).

Facultatif, pour vérifier le fichier et la connexion avant d'installer, dans un PowerShell :

```powershell
cd C:\Temp                                   # dossier où l'exe a été copié
Unblock-File .\printagent-windows-amd64.exe  # retire la marque « téléchargé d'Internet »
Get-FileHash .\printagent-windows-amd64.exe  # doit donner l'empreinte de SHA256SUMS
Test-NetConnection plateforme.exemple.fr -Port 443
```

`Test-NetConnection` doit répondre `TcpTestSucceeded : True`. Sinon, la plateforme n'est pas joignable depuis cette machine (pare-feu, proxy ou DNS interne) : régler ce point avant d'installer.

## 2. Installer par double-clic

Double-cliquez sur `printagent-windows-amd64.exe`. Windows demande l'autorisation d'apporter des modifications : répondez *Oui*. Une fenêtre s'ouvre et pose quatre questions :

1. **Adresse de la plateforme**, par exemple `https://plateforme.exemple.fr` (le `https://` peut être omis).
2. **Jeton de l'agent** : collez-le (clic droit ou Ctrl+V) puis Entrée. Rien ne s'affiche pendant la saisie ; le programme indique ensuite le nombre de caractères reçus. Il essaie aussitôt la connexion : si le jeton est refusé, il le redemande ; si la plateforme ne répond pas, il propose de réessayer, de corriger l'adresse ou le jeton, de passer par un proxy, ou de continuer quand même.
3. **Plages d'adresses** où chercher les imprimantes, séparées par des virgules ou des espaces (`192.168.10.0/24, 192.168.11.0/24`). Entrée seule : le réseau local de la machine, que la fenêtre affiche.
4. **Communauté SNMP** : Entrée pour garder `public`.

Un récapitulatif s'affiche ; Entrée lance l'installation. La fenêtre indique le résultat et attend Entrée avant de se fermer.

## 3. Vérifier

L'agent apparaît dans la plateforme, page **Agents**, dès l'essai de connexion. Pour voir son état et son journal, dans un PowerShell administrateur :

```powershell
& "C:\Program Files\printagent\printagent.exe" service status
Get-Content -Encoding UTF8 C:\ProgramData\printagent\printagent.log -Tail 20
```

Le journal indique le nombre d'adresses interrogées, les imprimantes trouvées, puis les envois. Le premier relevé part une à deux minutes après le démarrage.

## 4. Changer un réglage, mettre à jour

Double-cliquez à nouveau sur l'exe (le même, ou une nouvelle version). Le service étant déjà installé, la fenêtre affiche son état, la version installée et les réglages, puis propose :

- changer l'adresse de la plateforme (le jeton actuel est gardé si vous appuyez sur Entrée à sa question) ;
- changer le jeton ;
- changer les plages d'adresses ou la communauté SNMP ;
- mettre à jour le service avec ce programme, s'il s'agit d'une autre version ;
- désinstaller le service.

Chaque changement est enregistré et le service redémarre aussitôt. Rien n'est réinstallé : les relevés gardés et ceux en attente d'envoi restent.

## Installer en ligne de commande

Pour un déploiement scripté, dans un PowerShell **administrateur**. Si printagent est déjà installé, ne réinstallez pas : voir [Changer un réglage en ligne de commande](#changer-un-réglage-en-ligne-de-commande) et [Mettre à jour](#mettre-à-jour).

Le jeton se colle dans l'invite, jamais sur la ligne de commande :

```powershell
$env:PRINTAGENT_TOKEN = Read-Host "Jeton de l'agent"
.\printagent-windows-amd64.exe service install -server https://plateforme.exemple.fr
Remove-Item Env:PRINTAGENT_TOKEN
```

Sans plage indiquée, l'agent cherche les imprimantes sur le réseau local de la machine. Pour viser des plages précises, les ajouter **à la fin**, après les options, séparées par des espaces (adresse seule, plage `/24` ou nom d'hôte) :

```powershell
.\printagent-windows-amd64.exe service install -server https://plateforme.exemple.fr 192.168.10.0/24 192.168.11.0/24
```

Les mêmes plages en ignorant une adresse (ici la passerelle) :

```powershell
.\printagent-windows-amd64.exe service install -server https://plateforme.exemple.fr -exclude 192.168.10.1 192.168.10.0/24 192.168.11.0/24
```

| Option | Usage |
|---|---|
| `-exclude <adresses>` | Adresses ou plages à ne pas interroger |
| `-community <nom>` | Communauté SNMP, si ce n'est pas `public` |
| `-proxy http://hôte:port` | Proxy de sortie (mot de passe éventuel dans `$env:PRINTAGENT_PROXY_PASS`) |

L'installation :

- copie le programme dans `C:\Program Files\printagent` ;
- écrit la configuration et le jeton dans `C:\ProgramData\printagent`, réservé à SYSTEM, aux administrateurs et au service ;
- crée le service `printagent` et le démarre. Il tourne sous le compte LocalService, qui a les droits d'un simple utilisateur, en démarrage automatique différé. Windows le relance seul en cas de plantage.

Par défaut : un relevé par heure, une recherche de nouvelles imprimantes toutes les 4 heures, relevés conservés 30 jours sur la machine.

## Changer un réglage en ligne de commande

`service configure` ne change que les options données, puis redémarre le service. Quand l'adresse de la plateforme ou le jeton changent, la connexion est essayée avant d'enregistrer.

```powershell
$p = "C:\Program Files\printagent\printagent.exe"
& $p service configure -server https://plateforme.exemple.fr       # adresse de la plateforme
$env:PRINTAGENT_TOKEN = Read-Host "Jeton de l'agent"; & $p service configure; Remove-Item Env:PRINTAGENT_TOKEN   # jeton
& $p service configure 192.168.10.0/24 192.168.11.0/24             # plages (remplacent les anciennes)
& $p service configure -local                                       # revenir au réseau local de la machine
& $p service configure -community interne                           # communauté SNMP
```

## Mettre à jour

Le plus simple : double-cliquez sur le nouvel exe et choisissez *Mettre à jour le service*. En ligne de commande :

Téléchargez le nouvel exe depuis la [dernière version](https://github.com/printhub-app/printagent/releases/latest) et préparez-le comme à l'étape 1 (`Unblock-File`, `Get-FileHash`). Puis, dans un PowerShell administrateur :

```powershell
.\printagent-windows-amd64.exe service update
& "C:\Program Files\printagent\printagent.exe" version   # doit donner la nouvelle version
& "C:\Program Files\printagent\printagent.exe" service status
```

`service update` vérifie que la nouvelle version accepte la configuration, arrête le service, remplace le programme dans `C:\Program Files\printagent`, applique les réglages de la nouvelle version au service, puis le redémarre. La configuration, le jeton, les relevés gardés et ceux en attente d'envoi restent. Le jeton n'est pas redemandé. La dernière ligne du journal indique la version qui a démarré.

## Désinstaller

```powershell
& "C:\Program Files\printagent\printagent.exe" service uninstall
```

Les fichiers de `C:\ProgramData\printagent` restent ; les supprimer à la main si besoin.

## Dépannage

- **« arrêté après une erreur »** : la raison est à la fin du journal (jeton refusé, configuration invalide). Le service ne redémarre pas seul dans ce cas. Corriger le réglage (double-clic sur l'exe, ou `service configure`) : le service redémarre.
- **Aucune imprimante trouvée** : le journal liste les réseaux interrogés. Donner les bonnes plages (double-clic sur l'exe, ou `service configure`).
- **Coupure réseau** : les relevés non envoyés attendent sur la machine et partent au passage suivant.
- **Antivirus** : au besoin, autoriser `C:\Program Files\printagent\printagent.exe`.
