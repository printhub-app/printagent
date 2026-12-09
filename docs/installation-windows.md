# printagent : installation sur Windows

printagent relève les compteurs et les niveaux de consommables des imprimantes du réseau en SNMP, et les envoie à la plateforme de suivi du parc (son adresse vous est donnée avec le jeton de l'agent). Il tourne en service Windows, sans fenêtre, et redémarre seul.

| | |
|---|---|
| Téléchargement | [dernière version](https://github.com/printhub-app/printagent/releases/latest) |
| Fichier | `printagent-windows-amd64.exe` |
| Empreinte | dans `SHA256SUMS`, à côté de l'exe sur la page de la version |

## Prérequis

- Une machine Windows allumée en permanence, sur le réseau des imprimantes.
- Un PowerShell **administrateur**.
- Le **jeton de l'agent** (`pha_…`), transmis à part.
- Réseau, en sortie uniquement :

| Usage | Vers | Protocole | Port |
|---|---|---|---|
| Interroger les imprimantes | Imprimantes | SNMP (UDP) | 161 |
| Envoyer les relevés à la plateforme | `plateforme.exemple.fr` | HTTPS (TCP) | 443 |

Aucun port à ouvrir en entrée.

## 1. Préparer

Le programme n'est pas encore signé : le navigateur peut signaler un fichier « rarement téléchargé » (choisir *Conserver*), et Windows un « éditeur inconnu ».

```powershell
cd C:\Temp                                   # dossier où l'exe a été copié
Unblock-File .\printagent-windows-amd64.exe  # retire la marque « téléchargé d'Internet »
Get-FileHash .\printagent-windows-amd64.exe  # doit donner l'empreinte de SHA256SUMS
Test-NetConnection plateforme.exemple.fr -Port 443
```

`Test-NetConnection` doit répondre `TcpTestSucceeded : True`. Sinon, la plateforme n'est pas joignable depuis cette machine (pare-feu, proxy ou DNS interne) : régler ce point avant d'installer.

## 2. Déjà installé ?

Si printagent est déjà installé sur la machine, ne réinstallez pas : passez à [Mettre à jour](#mettre-à-jour).

## 3. Installer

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

## 4. Vérifier

```powershell
& "C:\Program Files\printagent\printagent.exe" service status
Get-Content -Encoding UTF8 C:\ProgramData\printagent\printagent.log -Tail 20
```

Le journal indique le nombre d'adresses interrogées, les imprimantes trouvées, puis les envois. Le premier relevé part une à deux minutes après le démarrage ; l'agent apparaît alors dans la plateforme, page **Agents**.

## Dépannage

- **« arrêté après une erreur »** : la raison est à la fin du journal (jeton refusé, configuration invalide). Le service ne redémarre pas seul dans ce cas. Corriger, puis désinstaller et réinstaller.
- **Aucune imprimante trouvée** : le journal liste les réseaux interrogés. Réinstaller en donnant les bonnes plages.
- **Coupure réseau** : les relevés non envoyés attendent sur la machine et partent au passage suivant.
- **Antivirus** : au besoin, autoriser `C:\Program Files\printagent\printagent.exe`.

## Mettre à jour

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
