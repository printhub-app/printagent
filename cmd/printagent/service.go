package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/printhub-app/printagent/internal/config"
	"github.com/printhub-app/printagent/internal/logfile"
	"github.com/printhub-app/printagent/internal/service"
	"github.com/printhub-app/printagent/internal/store"
)

const serviceUsage = `printagent service : l'agent en service Windows, macOS (launchd) ou Linux (systemd), qui démarre
avec la machine et redémarre seul après un plantage.

  printagent service install [options] [plage|adresse|nom]...   écrire la configuration, installer et démarrer
  printagent service configure [options] [plage|adresse|nom]... changer la configuration et redémarrer
  printagent service update [-config ...] [-data ...]           mettre à jour avec ce programme, réglages et relevés gardés
  printagent service uninstall                                   arrêter et retirer le service (les relevés restent)
  printagent service start | stop                                démarrer ou arrêter le service
  printagent service status                                      état, réglages, relevés gardés, file d'attente
  printagent service run                                         ce que lance le service (ou un essai en terminal)

install prend les options de run, avec d'autres valeurs par défaut : relevé toutes les heures
(-read-interval 1h), recherche des imprimantes toutes les 4 heures (-discover-interval 4h),
relevés gardés 30 jours sur la machine (-archive-days 30). Sans -server, les relevés restent sur la
machine. Le jeton (PRINTAGENT_TOKEN ou -token-file) et les mots de passe (PRINTAGENT_V3_AUTH_PASS,
PRINTAGENT_V3_PRIV_PASS, PRINTAGENT_PROXY_PASS) sont rangés à part, lisibles par le service seul.

configure ne change que les options données (printagent service configure -h), par exemple
l'adresse de la plateforme, le jeton (PRINTAGENT_TOKEN ou -token-file) ou les plages d'adresses.

update se lance avec le nouveau programme : il arrête le service, le remplace par lui-même, remet
le service aux réglages de cette version et le redémarre. La configuration, le jeton, les relevés
gardés et la file d'attente restent. Avec un -config ou un -data donnés à install, redonner les mêmes.

Windows : PowerShell en administrateur. Programme dans %ProgramFiles%\printagent, configuration,
journal (printagent.log) et relevés (readings) dans %ProgramData%\printagent.
macOS : sudo. Programme dans /usr/local/bin, configuration, journal et relevés dans
/Library/Application Support/printagent.
Linux : sudo. Configuration dans /etc/printagent, journal et relevés dans /var/lib/printagent.
`

// fatalError ends "service run" with service.ExitFatal, which systemd does not restart. Under
// launchd, service.Run ends a fatal error of the agent with status 0 instead; an error before the
// log is open (data folder, log file) still ends with ExitFatal, which launchd retries every minute.
type fatalError struct{ error }

func (e fatalError) Unwrap() error { return e.error }

func runServiceCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, serviceUsage)
		os.Exit(2)
	}
	switch cmd, args := args[0], args[1:]; cmd {
	case "install":
		return serviceInstall(args)
	case "update":
		return serviceUpdate(args)
	case "configure":
		return serviceConfigure(args)
	case "uninstall":
		return serviceUninstall(args)
	case "start":
		if err := service.Start(); err != nil {
			return err
		}
		fmt.Println("Service printagent démarré.")
	case "stop":
		if err := service.Stop(); err != nil {
			return err
		}
		fmt.Println("Service printagent arrêté.")
	case "status":
		return serviceStatus(args)
	case "run":
		if err := serviceRun(ctx, args); err != nil {
			return fatalError{err}
		}
	case "help", "-h", "--help":
		fmt.Print(serviceUsage)
	default:
		fmt.Fprint(os.Stderr, serviceUsage)
		os.Exit(2)
	}
	return nil
}

// pathFlags are where the service keeps its files; the defaults are the usual places of the system.
func pathFlags(flags *flag.FlagSet) (cfgPath, dataDir *string) {
	paths := config.DefaultPaths()
	cfgPath = flags.String("config", paths.Config, "fichier de configuration (les secrets sont à côté)")
	dataDir = flags.String("data", paths.Data, "dossier du journal, des relevés gardés et de la file d'attente")
	return cfgPath, dataDir
}

func serviceInstall(args []string) error {
	flags := flag.NewFlagSet("service install", flag.ExitOnError)
	var sf snmpFlags
	var df scanFlags
	var uf uploadFlags
	sf.register(flags)
	df.register(flags)
	uf.register(flags)
	cfgPath, dataDir := pathFlags(flags)
	readEvery := flags.Duration("read-interval", time.Hour, "temps entre deux relevés")
	discoverEvery := flags.Duration("discover-interval", 4*time.Hour, "temps entre deux recherches d'imprimantes")
	archiveDays := flags.Int("archive-days", 30, "jours de relevés gardés sur la machine (0 : aucun, avec -server seulement)")
	exclude := flags.String("exclude", "", "adresses ou plages à ne pas interroger, séparées par des virgules")
	specs := parseArgs(flags, args)
	if err := service.Supported(); err != nil {
		return err
	}
	if err := sf.validate(); err != nil {
		return err
	}

	cfg := config.Default()
	cfg.Targets, cfg.Exclude = specs, splitList(*exclude)
	cfg.SNMP, cfg.Discovery = sf.settings(), df.settings()
	cfg.Server, cfg.AllowHTTP, cfg.Proxy = uf.server, uf.allowHTTP, uf.proxy
	cfg.ReadInterval, cfg.DiscoverInterval = config.Duration(*readEvery), config.Duration(*discoverEvery)
	cfg.ArchiveDays = *archiveDays
	if err := cfg.Validate(); err != nil {
		return err
	}
	sec := secrets{v3Auth: os.Getenv("PRINTAGENT_V3_AUTH_PASS"), v3Priv: os.Getenv("PRINTAGENT_V3_PRIV_PASS")}
	if cfg.Server != "" {
		token, err := uf.token()
		if err != nil {
			return err
		}
		sec.token, sec.proxyPass = token, os.Getenv("PRINTAGENT_PROXY_PASS")
		// Checked before anything is written.
		if _, err := newSender(cfg.Server, cfg.AllowHTTP, sec.token, cfg.Proxy, sec.proxyPass); err != nil {
			return err
		}
	}
	if err := checkV3Passwords(cfg.SNMP, sec); err != nil {
		return err
	}
	exe, err := installService(cfg, sec, *cfgPath, *dataDir)
	if err != nil {
		return err
	}
	fmt.Print(installSummary(cfg, exe, *cfgPath, *dataDir))
	fmt.Println("Vérifier dans quelques minutes : printagent service status")
	return nil
}

// installService writes the config and the secrets, copies the program and installs the service,
// for a config already checked.
func installService(cfg config.Config, sec secrets, cfgPath, dataDir string) (exe string, err error) {
	// Before anything is written: the config file and the secrets of a running service would be
	// replaced otherwise, and taken at its next start.
	switch installed, err := service.Installed(); {
	case err != nil:
		return "", err
	case installed:
		return "", service.ErrInstalled
	}

	confDir := filepath.Dir(cfgPath)
	for _, dir := range []string{confDir, dataDir} {
		if err := config.SecureDir(dir); err != nil {
			return "", fmt.Errorf("%s : %w", dir, err)
		}
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		return "", err
	}
	for name, value := range map[string]string{
		config.TokenFile: sec.token, config.V3AuthFile: sec.v3Auth, config.V3PrivFile: sec.v3Priv, config.ProxyPassFile: sec.proxyPass,
	} {
		if err := config.WriteSecret(confDir, name, value); err != nil {
			return "", err
		}
	}
	exe = config.DefaultPaths().Bin
	if err := service.CopyExecutable(exe); err != nil {
		return "", fmt.Errorf("copie de printagent vers %s : %w", exe, err)
	}
	spec := service.Spec{Exe: exe, Args: []string{"service", "run", "-config", cfgPath, "-data", dataDir}, DataDir: dataDir}
	if err := service.Install(spec); err != nil {
		return "", err
	}
	return exe, nil
}

func installSummary(cfg config.Config, exe, cfgPath, dataDir string) string {
	platform := "aucune, les relevés restent sur la machine"
	if cfg.Server != "" {
		platform = cfg.Server
	}
	return fmt.Sprintf(`Service printagent installé et démarré.
  Programme :      %s
  Configuration :  %s
  Journal :        %s
  Relevés gardés : %s (%d jour(s))
  Plateforme :     %s
`, exe, cfgPath, filepath.Join(dataDir, "printagent.log"), filepath.Join(dataDir, "readings"), cfg.ArchiveDays, platform)
}

// checkV3Passwords refuses an SNMPv3 setting whose passwords are missing, which every printer
// would refuse anyway.
func checkV3Passwords(s config.SNMP, sec secrets) error {
	if s.Version != "3" {
		return nil
	}
	level := strings.ToLower(s.V3Level)
	if level != "noauthnopriv" && sec.v3Auth == "" {
		return errors.New("mot de passe SNMPv3 manquant : variable PRINTAGENT_V3_AUTH_PASS")
	}
	if (level == "" || level == "authpriv") && sec.v3Priv == "" {
		return errors.New("mot de passe de chiffrement SNMPv3 manquant : variable PRINTAGENT_V3_PRIV_PASS")
	}
	return nil
}

// serviceUpdate replaces the program of an installed service with the one running, and brings the
// service to the settings of this version. Everything that can fail is checked before the service
// stops; once stopped, it is started again whatever happens.
func serviceUpdate(args []string) error {
	flags := flag.NewFlagSet("service update", flag.ExitOnError)
	cfgPath, dataDir := pathFlags(flags)
	parseArgs(flags, args)
	if err := updateService(*cfgPath, *dataDir); err != nil {
		return err
	}
	fmt.Printf("Service printagent mis à jour en version %s et redémarré.\nVérifier dans quelques minutes : printagent service status\n", version)
	return nil
}

func updateService(cfgPath, dataDir string) error {
	if err := service.Supported(); err != nil {
		return err
	}
	switch installed, err := service.Installed(); {
	case err != nil:
		return err
	case !installed:
		return service.ErrNotInstalled
	}
	// This version must accept the config file, or the service would stop at its start.
	if _, err := loadConfig(cfgPath); err != nil {
		return err
	}
	// The rights of the folders change with the version: on Windows, the service now runs as
	// LocalService, which must reach them.
	for _, dir := range []string{filepath.Dir(cfgPath), dataDir} {
		if err := config.SecureDir(dir); err != nil {
			return fmt.Errorf("%s : %w", dir, err)
		}
	}

	if err := service.Stop(); err != nil {
		return err
	}
	exe := config.DefaultPaths().Bin
	spec := service.Spec{Exe: exe, Args: []string{"service", "run", "-config", cfgPath, "-data", dataDir}, DataDir: dataDir}
	err := service.CopyExecutable(exe)
	// On Windows, the process of the service may still hold its file a moment after it stopped.
	for try := 1; err != nil && try < 5; try++ {
		time.Sleep(time.Second)
		err = service.CopyExecutable(exe)
	}
	if err != nil {
		if serr := service.Start(); serr != nil {
			err = errors.Join(err, serr)
		}
		return fmt.Errorf("copie de printagent vers %s : %w (le service garde l'ancienne version)", exe, err)
	}
	return service.Upgrade(spec)
}

func serviceUninstall(args []string) error {
	flags := flag.NewFlagSet("service uninstall", flag.ExitOnError)
	cfgPath, dataDir := pathFlags(flags)
	parseArgs(flags, args)
	if err := service.Uninstall(); err != nil {
		return err
	}
	dirs := filepath.Dir(*cfgPath)
	if dirs != *dataDir {
		dirs += " et " + *dataDir
	}
	fmt.Printf("Service printagent retiré. Ses fichiers restent dans %s : les supprimer à la main au besoin.\n", dirs)
	return nil
}

func serviceStatus(args []string) error {
	flags := flag.NewFlagSet("service status", flag.ExitOnError)
	cfgPath, dataDir := pathFlags(flags)
	parseArgs(flags, args)

	state, err := service.Status()
	if err != nil {
		state = err.Error()
	}
	fmt.Printf("Service :        %s\n", state)
	fmt.Printf("Configuration :  %s\n", *cfgPath)
	archiveDir := filepath.Join(*dataDir, "readings")
	if cfg, err := config.Load(*cfgPath); err != nil {
		fmt.Printf("                 illisible : %v\n", err)
	} else {
		fmt.Printf("                 %s\n", describe(cfg, archiveDir))
	}
	switch files, newest, err := store.ArchiveSummary(archiveDir); {
	case err != nil:
		fmt.Printf("Relevés gardés : illisibles (%v)\n", err)
	case files == 0:
		fmt.Printf("Relevés gardés : aucun dans %s\n", archiveDir)
	default:
		fmt.Printf("Relevés gardés : %d fichier(s) dans %s, le dernier le %s\n", files, archiveDir, newest.Format("02/01/2006 à 15:04"))
	}
	if n, err := store.QueueLen(filepath.Join(*dataDir, "queue")); err == nil && n > 0 {
		fmt.Printf("En attente :     %d relevé(s) pas encore reçu(s) par la plateforme\n", n)
	}
	logPath := filepath.Join(*dataDir, "printagent.log")
	fmt.Printf("Journal :        %s\n", logPath)
	if line := lastLine(logPath); line != "" {
		fmt.Printf("                 %s\n", line)
	}
	return nil
}

// lastLine returns the last line of a file, read from its end.
func lastLine(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	start := max(0, info.Size()-4096)
	buf := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(buf), "\r\n"), "\n")
	return lines[len(lines)-1]
}

// serviceRun is what the service starts. It also runs in a terminal, to try a configuration, with
// the log on the screen as well.
func serviceRun(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("service run", flag.ExitOnError)
	cfgPath, dataDir := pathFlags(flags)
	parseArgs(flags, args)

	if _, err := os.Stat(*dataDir); errors.Is(err, fs.ErrNotExist) {
		if err := config.SecureDir(*dataDir); err != nil {
			return err
		}
	}
	logFile, err := logfile.Open(filepath.Join(*dataDir, "printagent.log"), 5<<20, 3)
	if err != nil {
		return err
	}
	defer logFile.Close()
	logOut = logFile
	if !service.IsService() {
		logOut = io.MultiWriter(logFile, os.Stderr)
	}
	// The standard log reports a printer whose SNMP stack crashed a probe.
	log.SetOutput(logOut)

	return service.Run(ctx, func(ctx context.Context) error {
		err := runConfigured(ctx, *cfgPath, *dataDir)
		if err != nil {
			logf("Arrêt sur erreur : %v", err)
		}
		return err
	})
}

// loadConfig loads and checks the config file of the service.
func loadConfig(cfgPath string) (config.Config, error) {
	cfg, err := config.Load(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		return config.Config{}, fmt.Errorf("configuration introuvable : %s (printagent service install la crée)", cfgPath)
	}
	if err != nil {
		return config.Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return config.Config{}, fmt.Errorf("%s : %w", cfgPath, err)
	}
	return cfg, nil
}

// runConfigured loads the config file and the secrets next to it, then runs the agent.
func runConfigured(ctx context.Context, cfgPath, dataDir string) error {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return err
	}
	dir := filepath.Dir(cfgPath)
	var sec secrets
	for name, dst := range map[string]*string{
		config.TokenFile: &sec.token, config.V3AuthFile: &sec.v3Auth, config.V3PrivFile: &sec.v3Priv, config.ProxyPassFile: &sec.proxyPass,
	} {
		if *dst, err = config.ReadSecret(dir, name); err != nil {
			return err
		}
	}
	if cfg.Server != "" && sec.token == "" {
		return fmt.Errorf("jeton de l'agent manquant : fichier %s", filepath.Join(dir, config.TokenFile))
	}
	return runAgent(ctx, cfg, sec, dataDir)
}
