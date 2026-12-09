package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/printhub-app/printagent/internal/config"
	"github.com/printhub-app/printagent/internal/service"
	"github.com/printhub-app/printagent/internal/upload"
)

const configureUsage = `printagent service configure [options] [plage|adresse|nom]...

Change la configuration d'un service installé, puis le redémarre. Seules les options données
changent ; les autres gardent leur valeur. Les adresses ou plages données remplacent celles de la
configuration ; -local revient au réseau local de la machine.

Le jeton se donne par PRINTAGENT_TOKEN ou -token-file, jamais sur la ligne de commande. Les mots de
passe PRINTAGENT_V3_AUTH_PASS, PRINTAGENT_V3_PRIV_PASS et PRINTAGENT_PROXY_PASS remplacent les
anciens quand ces variables existent.

Quand la plateforme, le jeton ou le proxy changent, la connexion à la plateforme est essayée avant
d'enregistrer (-no-check pour s'en passer, par exemple quand la plateforme n'est pas encore en ligne).

Exemples :
  printagent service configure -server https://printhub.exemple.fr
  printagent service configure 192.168.1.0/24 10.0.5.0/24
  printagent service configure -local -community interne

Options :
`

// configureOpts are the options of "service configure", filled from the current config, so that
// what is not given keeps its value.
type configureOpts struct {
	flags                    *flag.FlagSet
	sf                       snmpFlags
	df                       scanFlags
	uf                       uploadFlags
	cfgPath, dataDir         *string
	readEvery, discoverEvery *time.Duration
	archiveDays              *int
	exclude                  *string
	local, noCheck           *bool
}

func newConfigureOpts(cfg config.Config) *configureOpts {
	o := &configureOpts{flags: flag.NewFlagSet("service configure", flag.ExitOnError)}
	f := o.flags
	f.Usage = func() {
		fmt.Fprint(f.Output(), configureUsage)
		f.PrintDefaults()
	}
	o.sf.register(f)
	o.df.register(f)
	o.uf.register(f)
	o.cfgPath, o.dataDir = pathFlags(f)
	o.readEvery = f.Duration("read-interval", time.Duration(cfg.ReadInterval), "temps entre deux relevés")
	o.discoverEvery = f.Duration("discover-interval", time.Duration(cfg.DiscoverInterval), "temps entre deux recherches d'imprimantes")
	o.archiveDays = f.Int("archive-days", cfg.ArchiveDays, "jours de relevés gardés sur la machine")
	o.exclude = f.String("exclude", strings.Join(cfg.Exclude, ","), "adresses ou plages à ne pas interroger, séparées par des virgules (vide : aucune)")
	o.local = f.Bool("local", false, "interroger le réseau local de la machine au lieu des plages configurées")
	o.noCheck = f.Bool("no-check", false, "ne pas essayer la connexion à la plateforme avant d'enregistrer")

	// The values of the config replace the defaults of the options, and those of the environment:
	// only an option given on the line changes something.
	s := cfg.SNMP
	o.sf.version, o.sf.community, o.sf.port, o.sf.timeout, o.sf.retries = s.Version, s.Community, uint(s.Port), time.Duration(s.Timeout), s.Retries
	for dst, v := range map[*string]string{&o.sf.v3User: s.V3User, &o.sf.v3Level: s.V3Level, &o.sf.v3Auth: s.V3Auth, &o.sf.v3Priv: s.V3Priv} {
		if v != "" {
			*dst = v
		}
	}
	d := cfg.Discovery
	o.df.concurrency, o.df.rate, o.df.maxHosts, o.df.probeTimeout = d.Concurrency, d.Rate, d.MaxHosts, time.Duration(d.ProbeTimeout)
	o.uf.server, o.uf.allowHTTP, o.uf.proxy = cfg.Server, cfg.AllowHTTP, cfg.Proxy
	return o
}

// config returns the config with the options applied.
func (o *configureOpts) config(cur config.Config, specs []string) (config.Config, error) {
	if len(specs) > 0 && *o.local {
		return config.Config{}, errors.New("-local et des plages d'adresses à la fois : choisir l'un ou l'autre")
	}
	if err := o.sf.validate(); err != nil {
		return config.Config{}, err
	}
	cfg := cur
	switch {
	case *o.local:
		cfg.Targets = []string{}
	case len(specs) > 0:
		cfg.Targets = specs
	}
	cfg.Exclude = splitList(*o.exclude)
	cfg.SNMP, cfg.Discovery = o.sf.settings(), o.df.settings()
	cfg.Server, cfg.AllowHTTP, cfg.Proxy = o.uf.server, o.uf.allowHTTP, o.uf.proxy
	cfg.ReadInterval, cfg.DiscoverInterval = config.Duration(*o.readEvery), config.Duration(*o.discoverEvery)
	cfg.ArchiveDays = *o.archiveDays
	if err := cfg.Validate(); err != nil {
		return config.Config{}, err
	}
	return cfg, nil
}

// cfgPathIn finds -config in the arguments, before the config is loaded to fill the options.
func cfgPathIn(args []string) string {
	o := newConfigureOpts(config.Default())
	o.flags.SetOutput(discard{})
	o.flags.Init("service configure", flag.ContinueOnError)
	for len(args) > 0 {
		if err := o.flags.Parse(args); err != nil {
			break
		}
		args = o.flags.Args()
		if len(args) > 0 {
			args = args[1:]
		}
	}
	return *o.cfgPath
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func serviceConfigure(args []string) error {
	cfgPath := cfgPathIn(args)
	cur, err := config.Load(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		// Shown with -h as well, before the config exists.
		cur, err = config.Default(), nil
	}
	if err != nil {
		return err
	}
	o := newConfigureOpts(cur)
	specs := parseArgs(o.flags, args)
	if _, err := os.Stat(*o.cfgPath); err != nil {
		return fmt.Errorf("configuration introuvable : %s (printagent service install la crée)", *o.cfgPath)
	}
	cfg, err := o.config(cur, specs)
	if err != nil {
		return err
	}

	dir := filepath.Dir(*o.cfgPath)
	changes := map[string]string{}
	token, err := o.uf.token()
	if err != nil {
		return err
	}
	if token != "" {
		changes[config.TokenFile] = token
	}
	for env, name := range map[string]string{
		"PRINTAGENT_V3_AUTH_PASS": config.V3AuthFile, "PRINTAGENT_V3_PRIV_PASS": config.V3PrivFile, "PRINTAGENT_PROXY_PASS": config.ProxyPassFile,
	} {
		if v, ok := os.LookupEnv(env); ok {
			changes[name] = v
		}
	}
	sec, err := secretsWith(dir, changes)
	if err != nil {
		return err
	}
	if err := checkV3Passwords(cfg.SNMP, sec); err != nil {
		return err
	}
	if cfg.Server != "" {
		up, err := newSender(cfg.Server, cfg.AllowHTTP, sec.token, cfg.Proxy, sec.proxyPass)
		if err != nil {
			return err
		}
		platformChanged := cfg.Server != cur.Server || cfg.AllowHTTP != cur.AllowHTTP || cfg.Proxy != cur.Proxy ||
			changes[config.TokenFile] != "" || changes[config.ProxyPassFile] != ""
		if platformChanged && !*o.noCheck {
			if err := checkPlatform(up); err != nil {
				return fmt.Errorf("%w\nRien n'a été changé. Corriger, ou relancer avec -no-check pour enregistrer quand même.", err)
			}
			fmt.Println("Connexion à la plateforme réussie, jeton accepté.")
		}
	}
	restarted, err := saveConfig(*o.cfgPath, cfg, changes)
	if err != nil {
		return err
	}
	archiveDir := ""
	if cfg.ArchiveDays > 0 {
		archiveDir = filepath.Join(*o.dataDir, "readings")
	}
	fmt.Printf("Configuration enregistrée dans %s.\n  %s\n", *o.cfgPath, describe(cfg, archiveDir))
	if restarted {
		fmt.Println("Service printagent redémarré. Vérifier dans quelques minutes : printagent service status")
	} else {
		fmt.Println("Le service printagent n'est pas installé : la configuration servira à son installation.")
	}
	return nil
}

// secretsWith reads the secrets next to the config, with the changes about to be written.
func secretsWith(dir string, changes map[string]string) (secrets, error) {
	var sec secrets
	for name, dst := range map[string]*string{
		config.TokenFile: &sec.token, config.V3AuthFile: &sec.v3Auth, config.V3PrivFile: &sec.v3Priv, config.ProxyPassFile: &sec.proxyPass,
	} {
		if v, ok := changes[name]; ok {
			*dst = v
			continue
		}
		v, err := config.ReadSecret(dir, name)
		if err != nil {
			return secrets{}, err
		}
		*dst = v
	}
	return sec, nil
}

// checkPlatform tries the platform once, within 20 seconds.
func checkPlatform(up upload.Config) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	up.Timeout = 15 * time.Second
	return upload.Check(ctx, up)
}

// saveConfig writes a checked config and the secrets that change, then restarts the service when
// it is installed, so that it takes them.
func saveConfig(cfgPath string, cfg config.Config, changes map[string]string) (restarted bool, err error) {
	if err := cfg.Validate(); err != nil {
		return false, err
	}
	installed, err := service.Installed()
	if err != nil {
		return false, err
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		return false, err
	}
	dir := filepath.Dir(cfgPath)
	for name, value := range changes {
		if err := config.WriteSecret(dir, name, value); err != nil {
			return false, err
		}
	}
	if !installed {
		return false, nil
	}
	if err := service.Stop(); err != nil {
		return false, err
	}
	if err := service.Start(); err != nil {
		return false, fmt.Errorf("configuration enregistrée, mais service pas redémarré : %w", err)
	}
	return true, nil
}
