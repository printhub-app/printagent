# printagent : installation sur Windows

printagent relève les compteurs et les niveaux de consommables des imprimantes du réseau, et les envoie à la plateforme de suivi du parc. Il tourne en service Windows, sans fenêtre, et redémarre seul avec la machine.

Il vous faut :

- une machine Windows allumée en permanence, sur le réseau des imprimantes, et un compte administrateur ;
- l'**adresse de la plateforme** et le **jeton de l'agent** (`pha_…`), qui vous ont été transmis ;
- le fichier `printagent-windows-amd64.exe`, sur la page de la [dernière version](https://github.com/printhub-app/printagent/releases/latest).

## Installer

1. Double-cliquez sur `printagent-windows-amd64.exe`.
2. Si Windows affiche « Windows a protégé votre ordinateur », cliquez sur *Informations complémentaires*, puis *Exécuter quand même*. À la demande d'autorisation, répondez *Oui*.
3. Répondez aux questions :
   - **Adresse de la plateforme**, par exemple `plateforme.exemple.fr` ;
   - **Jeton de l'agent** : collez-le (clic droit ou Ctrl+V) puis Entrée. Rien ne s'affiche pendant la saisie, c'est normal ;
   - **Plages d'adresses** : Entrée seule pour le réseau de la machine, ou par exemple `192.168.10.0/24, 192.168.11.0/24` ;
   - **Communauté SNMP** : Entrée pour garder `public`.
4. Appuyez sur Entrée pour confirmer, puis attendez.

Le programme vérifie l'adresse et le jeton avant d'installer, puis suit le premier passage de l'agent, avec une barre de progression : adresses interrogées, imprimantes trouvées, relevés envoyés. Il se termine par « Tout fonctionne », ou par ce qu'il faut corriger. C'est fini : vous pouvez fermer la fenêtre. Vous pouvez aussi fermer la fenêtre sans attendre, ou appuyer sur Entrée : l'agent continue en arrière-plan.

## Changer un réglage, mettre à jour, désinstaller

Double-cliquez à nouveau sur l'exe : le même, ou une nouvelle version pour mettre à jour. Le programme voit que l'agent est installé et propose de changer l'adresse, le jeton, les plages ou la communauté, de mettre à jour, ou de désinstaller. Les relevés et les réglages sont gardés ; rien n'est réinstallé. L'agent relit aussitôt les imprimantes qu'il connaît : la fenêtre confirme l'envoi en quelques secondes.

## Si quelque chose ne va pas

Le programme explique chaque problème au moment où il se présente :

- **Jeton refusé** : il redemande le jeton. Copiez-le à nouveau depuis la plateforme, sans espace.
- **Plateforme injoignable** : il indique la cause probable (adresse mal tapée, pare-feu, proxy, certificat) et propose de réessayer, de corriger l'adresse, de passer par un proxy (`http://proxy.votre-domaine.fr:3128`) ou de continuer quand même ; l'agent réessaiera alors seul. La machine doit pouvoir sortir en HTTPS (port 443) vers la plateforme.
- **Aucune imprimante trouvée** : relancez le programme et donnez les plages d'adresses des imprimantes, ou la communauté SNMP si elle n'est pas `public`. Les imprimantes doivent répondre en SNMP (UDP 161) depuis cette machine.
- **Antivirus** : au besoin, autoriser `C:\Program Files\printagent\printagent.exe`.

## Annexe : pour les administrateurs

**Ce que fait l'installation.** Le programme est copié dans `C:\Program Files\printagent`. La configuration et le jeton vont dans `C:\ProgramData\printagent`, réservé à SYSTEM, aux administrateurs et au service, avec le journal `printagent.log` et les relevés gardés 30 jours. Le service `printagent` tourne sous le compte LocalService (droits d'un simple utilisateur), en démarrage automatique différé ; Windows le relance seul en cas de plantage. Par défaut, un relevé par heure et une recherche de nouvelles imprimantes toutes les 4 heures. Réseau en sortie uniquement : SNMP (UDP 161) vers les imprimantes, HTTPS (TCP 443) vers la plateforme ; aucun port en entrée.

**Vérifier le fichier.** L'empreinte de l'exe est dans `SHA256SUMS`, sur la page de la version : `Get-FileHash .\printagent-windows-amd64.exe` dans PowerShell doit donner la même. Le programme n'est pas encore signé, d'où l'avertissement de Windows et l'éditeur « inconnu ».

**État et journal**, dans un PowerShell administrateur :

```powershell
& "C:\Program Files\printagent\printagent.exe" service status
Get-Content -Encoding UTF8 C:\ProgramData\printagent\printagent.log -Tail 20
```

**En ligne de commande**, pour un déploiement scripté (PowerShell administrateur). Le jeton se colle dans l'invite, jamais sur la ligne de commande ; les plages vont à la fin :

```powershell
$env:PRINTAGENT_TOKEN = Read-Host "Jeton de l'agent"
.\printagent-windows-amd64.exe service install -server https://plateforme.exemple.fr 192.168.10.0/24
Remove-Item Env:PRINTAGENT_TOKEN
```

Options utiles : `-exclude <adresses>` (à ne pas interroger), `-community <nom>`, `-proxy http://hôte:port` (mot de passe dans `$env:PRINTAGENT_PROXY_PASS`). Lancé sans argument depuis un terminal, l'exe affiche son aide ; `.\printagent-windows-amd64.exe setup` ouvre l'assistant.

Changer un réglage (seules les options données changent, puis le service redémarre), mettre à jour, désinstaller :

```powershell
$p = "C:\Program Files\printagent\printagent.exe"
& $p service configure -server https://plateforme.exemple.fr
& $p service configure 192.168.10.0/24 192.168.11.0/24     # ou -local pour le réseau de la machine
$env:PRINTAGENT_TOKEN = Read-Host "Jeton"; & $p service configure; Remove-Item Env:PRINTAGENT_TOKEN
.\printagent-windows-amd64.exe service update               # avec le nouvel exe
& $p service uninstall                                      # les fichiers de C:\ProgramData\printagent restent
```

Linux, Raspberry Pi et macOS : [installation-linux-macos.md](installation-linux-macos.md).
