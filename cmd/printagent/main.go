package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/printhub-app/printagent/internal/agent"
	"github.com/printhub-app/printagent/internal/config"
	"github.com/printhub-app/printagent/internal/discovery"
	"github.com/printhub-app/printagent/internal/printer"
	"github.com/printhub-app/printagent/internal/service"
	"github.com/printhub-app/printagent/internal/snmp"
	"github.com/printhub-app/printagent/internal/store"
	"github.com/printhub-app/printagent/internal/upload"
)

// version is set by "make dist VERSION=x.y.z"; a plain go build says dev.
var version = "dev"

const usage = `printagent : relevé des imprimantes en SNMP, en lecture seule.

Commandes :
  printagent discover [options] [plage|adresse|nom]...   trouver les imprimantes d'un réseau
  printagent read [options] <adresse|nom>...             relever une ou plusieurs imprimantes (JSON)
  printagent read -replay <fichier> [adresse]            relire un relevé enregistré avec snmpwalk
  printagent scan [options] [plage|adresse|nom]...       trouver puis relever les imprimantes (JSON)
  printagent run [options] [plage|adresse|nom]...        relever en continu, envoyer et garder les relevés
  printagent setup                                       installation guidée (double-clic sur printagent.exe)
  printagent service install|configure|update|uninstall|start|stop|status|run
                                                         l'agent en service Windows, macOS ou Linux (printagent service -h)
  printagent version

Sans plage, discover, scan et run interrogent le réseau local de la machine. Un nom d'hôte
(imprimante-accueil.exemple.local) est résolu à chaque passage, pour suivre une adresse qui change.
Avec -server, read et scan envoient les relevés à la plateforme au lieu de les afficher.

Exemples :
  printagent discover
  printagent discover 192.168.1.0/24
  printagent scan -community public -o releve.json 192.168.1.0/24
  printagent scan -server https://printhub.exemple.fr 192.168.1.0/24
  printagent run -server https://printhub.exemple.fr -interval 15m 192.168.1.0/24

Jeton de l'agent : variable d'environnement PRINTAGENT_TOKEN ou fichier indiqué par -token-file.
Mots de passe SNMPv3 : variables d'environnement PRINTAGENT_V3_AUTH_PASS et PRINTAGENT_V3_PRIV_PASS.
Proxy vers la plateforme : -proxy, mot de passe dans PRINTAGENT_PROXY_PASS. Le SNMP n'y passe jamais.
« printagent <commande> -h » détaille les options.
`

// The queue on disk stops growing at whichever limit comes first.
const (
	queueMaxReadings = 50_000
	queueMaxBytes    = 200 << 20
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		// A double click in the explorer gives no argument: the guided install then, rather than this
		// help in a window that closes at once.
		if !ownConsole() {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		args = []string{"setup"}
	}
	if args[0] == "setup" {
		// No signal handler here: Ctrl+C leaves the wizard at once, nothing being written before the
		// last answer.
		pauseOnExit = ownConsole()
		exit(runSetup(args[1:]))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch cmd, args := args[0], args[1:]; cmd {
	case "discover":
		err = runDiscover(ctx, args)
	case "read":
		err = runRead(ctx, args)
	case "scan":
		err = runScan(ctx, args)
	case "run":
		err = runLoop(ctx, args)
	case "service":
		err = runServiceCmd(ctx, args)
	case "version", "-version", "--version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	stop()
	exit(err)
}

// pauseOnExit keeps the window of a double click open until a key is pressed, so that the result
// can be read.
var pauseOnExit bool

func exit(err error) {
	code := 0
	if err != nil {
		fmt.Fprintln(os.Stderr, "erreur :", err)
		code = 1
		if errors.As(err, new(fatalError)) {
			code = service.ExitFatal
		}
	}
	if pauseOnExit {
		fmt.Print("\nAppuyez sur Entrée pour fermer cette fenêtre.")
		stdin.Line()
	}
	os.Exit(code)
}

type snmpFlags struct {
	community string
	version   string
	port      uint
	timeout   time.Duration
	retries   int
	v3User    string
	v3Level   string
	v3Auth    string
	v3Priv    string
}

func (f *snmpFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.community, "community", envOr("PRINTAGENT_COMMUNITY", "public"), "communauté SNMP (v1 et v2c)")
	fs.StringVar(&f.version, "snmp-version", "2c", "version SNMP : 1, 2c ou 3")
	fs.UintVar(&f.port, "port", 161, "port SNMP des imprimantes")
	fs.DurationVar(&f.timeout, "timeout", 3*time.Second, "délai d'attente d'une réponse")
	fs.IntVar(&f.retries, "retries", 1, "nouvelles tentatives par requête")
	fs.StringVar(&f.v3User, "v3-user", "", "utilisateur SNMPv3")
	fs.StringVar(&f.v3Level, "v3-level", "authPriv", "niveau SNMPv3 : noAuthNoPriv, authNoPriv ou authPriv")
	fs.StringVar(&f.v3Auth, "v3-auth", "SHA", "authentification SNMPv3 : MD5, SHA, SHA224, SHA256, SHA384, SHA512")
	fs.StringVar(&f.v3Priv, "v3-priv", "AES", "chiffrement SNMPv3 : DES, AES, AES192, AES256")
}

func (f *snmpFlags) validate() error {
	// The port goes into 16 bits: 70000 would have become 4464 without a word.
	if f.port < 1 || f.port > 65535 {
		return fmt.Errorf("-port : %d hors limites (1 à 65535)", f.port)
	}
	if f.timeout <= 0 {
		return errors.New("-timeout : une durée positive, par exemple 3s")
	}
	if f.retries < 0 {
		return errors.New("-retries : 0 ou plus")
	}
	switch f.version {
	case "1", "2c":
		return nil
	case "3":
		if f.v3User == "" {
			return errors.New("SNMPv3 : indiquer l'utilisateur avec -v3-user")
		}
		return nil
	}
	return fmt.Errorf("version SNMP inconnue : %q (1, 2c ou 3)", f.version)
}

// settings are the options as the config file writes them. SNMPv3 settings stay out of a v1 or
// v2c file.
func (f *snmpFlags) settings() config.SNMP {
	s := config.SNMP{Version: f.version, Community: f.community, Port: int(f.port), Timeout: config.Duration(f.timeout), Retries: f.retries}
	if f.version == "3" {
		s.V3User, s.V3Level, s.V3Auth, s.V3Priv = f.v3User, f.v3Level, f.v3Auth, f.v3Priv
	}
	return s
}

// conn takes the SNMPv3 passwords from the environment, never from the command line.
func (f *snmpFlags) conn() snmpConn {
	return snmpConn{settings: f.settings(), authPass: os.Getenv("PRINTAGENT_V3_AUTH_PASS"), privPass: os.Getenv("PRINTAGENT_V3_PRIV_PASS")}
}

// snmpConn is what it takes to open an SNMP session with a printer.
type snmpConn struct {
	settings config.SNMP
	authPass string
	privPass string
}

func (c snmpConn) config(addr string, timeout time.Duration, retries int) snmp.Config {
	s := c.settings
	return snmp.Config{
		Address:   addr,
		Port:      uint16(s.Port),
		Version:   s.Version,
		Community: s.Community,
		Timeout:   timeout,
		Retries:   retries,
		V3: snmp.V3Config{
			User:      s.V3User,
			Level:     s.V3Level,
			AuthProto: s.V3Auth,
			AuthPass:  c.authPass,
			PrivProto: s.V3Priv,
			PrivPass:  c.privPass,
		},
	}
}

// prober asks an address whether it answers SNMP and implements the Printer-MIB, without retry:
// discovery goes over many silent addresses, and asks those a second time anyway.
func (c snmpConn) prober(timeout time.Duration) discovery.Prober {
	return func(ctx context.Context, addr string) (discovery.Result, bool) {
		cl, err := snmp.Dial(ctx, c.config(addr, timeout, 0))
		if err != nil {
			return discovery.Result{}, false
		}
		defer cl.Close()
		descr, name, isPrinter, err := printer.Probe(cl)
		if err != nil {
			return discovery.Result{}, false
		}
		return discovery.Result{Address: addr, Printer: isPrinter, SysName: name, SysDescr: descr}, true
	}
}

// read reads one printer. A printer that cannot be reached still gives a reading, which says why.
// A device whose answers crash the SNMP decoder gives such a reading too, instead of bringing the
// agent down at every round, as discovery already does with its probes.
func (c snmpConn) read(ctx context.Context, addr string) (r printer.Reading) {
	failed := func(why string) printer.Reading {
		return printer.Reading{Address: addr, CollectedAt: time.Now().UTC(), Counters: []printer.Counter{},
			Supplies: []printer.Supply{}, Warnings: []string{why}}
	}
	defer func() {
		if p := recover(); p != nil {
			r = failed(fmt.Sprintf("SNMP answer that could not be decoded: %v", p))
		}
	}()
	cl, err := snmp.Dial(ctx, c.config(addr, time.Duration(c.settings.Timeout), c.settings.Retries))
	if err != nil {
		return failed(err.Error())
	}
	defer cl.Close()
	return printer.Read(cl, addr, time.Now())
}

type scanFlags struct {
	concurrency  int
	rate         int
	maxHosts     int
	probeTimeout time.Duration
}

func (f *scanFlags) register(fs *flag.FlagSet) {
	fs.IntVar(&f.concurrency, "concurrency", 16, "adresses interrogées en même temps")
	fs.IntVar(&f.rate, "rate", 50, "adresses interrogées par seconde, au plus")
	fs.IntVar(&f.maxHosts, "max-hosts", 1024, "nombre maximal d'adresses par recherche")
	fs.DurationVar(&f.probeTimeout, "probe-timeout", time.Second, "délai d'attente pendant la recherche")
}

func (f *scanFlags) settings() config.Discovery {
	return config.Discovery{Concurrency: f.concurrency, Rate: f.rate, MaxHosts: f.maxHosts, ProbeTimeout: config.Duration(f.probeTimeout)}
}

func discover(ctx context.Context, conn snmpConn, df *scanFlags, specs []string) ([]discovery.Result, error) {
	if df.probeTimeout <= 0 || df.maxHosts < 1 {
		return nil, errors.New("-probe-timeout et -max-hosts : des valeurs positives")
	}
	if len(specs) == 0 {
		nets, err := discovery.LocalNetworks(df.maxHosts)
		if err != nil || len(nets) == 0 {
			return nil, errors.New("aucun réseau local détecté : indiquer une plage, par exemple 192.168.1.0/24")
		}
		fmt.Fprintln(os.Stderr, "Réseau local détecté :")
		for _, n := range nets {
			fmt.Fprintf(os.Stderr, "  %s %s\n", n.Prefix, n.Note)
			specs = append(specs, n.Prefix.String())
		}
	}
	targets, err := discovery.Parse(specs, df.maxHosts)
	if err != nil {
		return nil, err
	}
	addrs := targets.Addrs
	for _, name := range targets.Names {
		a, err := discovery.Lookup(ctx, name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s : nom introuvable (%v)\n", name, err)
			continue
		}
		if !slices.Contains(addrs, a) {
			addrs = append(addrs, a)
		}
	}
	fmt.Fprintf(os.Stderr, "Recherche sur %d adresse(s), avec un second passage pour les imprimantes en veille...\n", len(addrs))
	return discovery.Discover(ctx, addrs, df.concurrency, df.rate, conn.prober(df.probeTimeout)), nil
}

func runDiscover(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("discover", flag.ExitOnError)
	var sf snmpFlags
	var df scanFlags
	sf.register(fs)
	df.register(fs)
	asJSON := fs.Bool("json", false, "sortie JSON")
	specs := parseArgs(fs, args)
	if err := sf.validate(); err != nil {
		return err
	}

	results, err := discover(ctx, sf.conn(), &df, specs)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(os.Stdout, results, true)
	}
	printers := 0
	for _, r := range results {
		kind := "autre"
		if r.Printer {
			kind = "imprimante"
			printers++
		}
		fmt.Printf("%-15s  %-10s  %s\n", r.Address, kind, truncate(r.SysDescr, 70))
	}
	fmt.Fprintf(os.Stderr, "%d équipement(s) SNMP, dont %d imprimante(s).\n", len(results), printers)
	return nil
}

func runRead(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("read", flag.ExitOnError)
	var sf snmpFlags
	var uf uploadFlags
	sf.register(fs)
	uf.register(fs)
	replay := fs.String("replay", "", "relire un relevé enregistré avec snmpwalk -ObentU, daté de la modification du fichier")
	out := fs.String("o", "", "écrire le JSON dans ce fichier")
	compact := fs.Bool("compact", false, "JSON sur une seule ligne")
	addrs := parseArgs(fs, args)

	var readings []printer.Reading
	if *replay != "" {
		r, err := readReplay(*replay, addrs, uf.server != "")
		if err != nil {
			return err
		}
		readings = append(readings, r)
	} else {
		if len(addrs) == 0 {
			return errors.New("indiquer au moins une adresse")
		}
		if err := sf.validate(); err != nil {
			return err
		}
		for _, arg := range addrs {
			addr, err := readTarget(ctx, arg)
			if err != nil {
				return err
			}
			readings = append(readings, sf.conn().read(ctx, addr))
		}
	}
	return deliver(ctx, &uf, *out, readings, !*compact)
}

// readTarget returns the IPv4 address of a printer given by address or by host name: a reading
// always carries an address, which the platform stores.
func readTarget(ctx context.Context, s string) (string, error) {
	if strings.Contains(s, "/") {
		return "", fmt.Errorf("%s : une adresse ou un nom, pas une plage (utiliser scan)", s)
	}
	t, err := discovery.Parse([]string{s}, 1)
	if err != nil {
		return "", err
	}
	if len(t.Names) == 1 {
		a, err := discovery.Lookup(ctx, t.Names[0])
		if err != nil {
			return "", fmt.Errorf("%s : nom introuvable (%v)", s, err)
		}
		return a.String(), nil
	}
	return t.Addrs[0].String(), nil
}

// readReplay reads a recorded walk as the printer would have answered, dated when the walk was
// written. A replay sent without the address of its printer would replace that address on the
// platform with a file name, so it is refused.
func readReplay(path string, addrs []string, sending bool) (printer.Reading, error) {
	if len(addrs) > 1 {
		return printer.Reading{}, errors.New("-replay : une seule adresse, celle de l'imprimante relevée")
	}
	info, err := os.Stat(path)
	if err != nil {
		return printer.Reading{}, err
	}
	address := replayAddress(path, addrs)
	if address == "" {
		if sending {
			return printer.Reading{}, errors.New("adresse de l'imprimante inconnue : l'indiquer après le fichier, par exemple printagent read -replay walk.snmpwalk 192.168.1.50")
		}
		address = "replay:" + filepath.Base(path)
	}
	c, err := snmp.OpenReplay(path)
	if err != nil {
		return printer.Reading{}, err
	}
	return printer.Read(c, address, info.ModTime()), nil
}

// replayAddress is the address given after the file, or else the name of its folder when that is an
// IP address (a walk saved as 192.168.1.50/walk.snmpwalk).
func replayAddress(path string, addrs []string) string {
	if len(addrs) == 1 {
		return addrs[0]
	}
	if dir := filepath.Base(filepath.Dir(path)); net.ParseIP(dir) != nil {
		return dir
	}
	return ""
}

func runScan(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("scan", flag.ExitOnError)
	var sf snmpFlags
	var df scanFlags
	var uf uploadFlags
	sf.register(fs)
	df.register(fs)
	uf.register(fs)
	out := fs.String("o", "", "écrire le JSON dans ce fichier")
	compact := fs.Bool("compact", false, "JSON sur une seule ligne")
	specs := parseArgs(fs, args)
	if err := sf.validate(); err != nil {
		return err
	}
	if _, err := uf.sender(); err != nil {
		return err // Before a scan that may take minutes.
	}

	conn := sf.conn()
	results, err := discover(ctx, conn, &df, specs)
	if err != nil {
		return err
	}
	readings := []printer.Reading{}
	for _, r := range results {
		if !r.Printer || ctx.Err() != nil {
			continue
		}
		fmt.Fprintf(os.Stderr, "Relevé de %s...\n", r.Address)
		readings = append(readings, conn.read(ctx, r.Address))
	}
	fmt.Fprintf(os.Stderr, "%d imprimante(s) relevée(s).\n", len(readings))
	if err := ctx.Err(); err != nil {
		return err
	}
	return deliver(ctx, &uf, *out, readings, !*compact)
}

// secrets stay apart from the settings: they never appear on a command line or in the config file.
type secrets struct {
	token     string
	v3Auth    string
	v3Priv    string
	proxyPass string
}

// runLoop is the agent in a terminal, set by its options, with its log on the error output.
// "printagent service" runs the same loop from a config file, as a service.
func runLoop(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var sf snmpFlags
	var df scanFlags
	var uf uploadFlags
	sf.register(fs)
	df.register(fs)
	uf.register(fs)
	interval := fs.Duration("interval", 15*time.Minute, "temps entre deux relevés")
	discoverEvery := fs.Duration("discover-interval", 0, "temps entre deux recherches d'imprimantes (par défaut, celui de -interval)")
	archiveDays := fs.Int("archive-days", 0, "jours de relevés gardés dans <data>/readings (0 : aucun)")
	dataDir := fs.String("data", config.UserDataDir(), "dossier de la file d'attente et de l'archive")
	exclude := fs.String("exclude", "", "adresses ou plages à ne pas interroger, séparées par des virgules")
	specs := parseArgs(fs, args)
	if err := sf.validate(); err != nil {
		return err
	}
	if uf.server == "" && *archiveDays == 0 {
		return errors.New("indiquer la plateforme avec -server (ou PRINTAGENT_SERVER), ou garder les relevés avec -archive-days")
	}
	if *interval < time.Minute {
		return errors.New("-interval : une minute au moins")
	}
	if *discoverEvery == 0 {
		*discoverEvery = *interval
	}
	if *discoverEvery < *interval {
		return errors.New("-discover-interval : au moins la durée de -interval")
	}

	cfg := config.Default()
	cfg.Targets, cfg.Exclude = specs, splitList(*exclude)
	cfg.SNMP, cfg.Discovery = sf.settings(), df.settings()
	cfg.Server, cfg.AllowHTTP, cfg.Proxy = uf.server, uf.allowHTTP, uf.proxy
	cfg.ReadInterval, cfg.DiscoverInterval = config.Duration(*interval), config.Duration(*discoverEvery)
	cfg.ArchiveDays = *archiveDays
	if err := cfg.Validate(); err != nil {
		return err
	}
	token, err := uf.token()
	if err != nil {
		return err
	}
	sec := secrets{token: token, v3Auth: os.Getenv("PRINTAGENT_V3_AUTH_PASS"), v3Priv: os.Getenv("PRINTAGENT_V3_PRIV_PASS"),
		proxyPass: os.Getenv("PRINTAGENT_PROXY_PASS")}
	return runAgent(ctx, cfg, sec, *dataDir)
}

// runAgent runs the loop of the agent until ctx is done: discovery and readings on their cadences,
// archive and queue in dataDir, upload when there is a platform.
func runAgent(ctx context.Context, cfg config.Config, sec secrets, dataDir string) error {
	targets, err := discovery.Parse(cfg.Targets, cfg.Discovery.MaxHosts)
	if err != nil {
		return err
	}
	exclude, err := discovery.ParseExclude(cfg.Exclude)
	if err != nil {
		return err
	}
	conn := snmpConn{settings: cfg.SNMP, authPass: sec.v3Auth, privPass: sec.v3Priv}
	probe := conn.prober(time.Duration(cfg.Discovery.ProbeTimeout))
	s := agent.Settings{
		Targets:          targets,
		Exclude:          exclude,
		MaxHosts:         cfg.Discovery.MaxHosts,
		ReadInterval:     time.Duration(cfg.ReadInterval),
		DiscoverInterval: time.Duration(cfg.DiscoverInterval),
	}
	if cfg.ArchiveDays > 0 {
		s.ArchiveDir, s.ArchiveDays = filepath.Join(dataDir, "readings"), cfg.ArchiveDays
	}
	s.StateFile, s.StateKey = filepath.Join(dataDir, "printers.json"), stateKey(cfg)
	prog := &progressFile{path: filepath.Join(dataDir, "progress.json")}
	f := agent.Funcs{
		Local:  localPrefixes(cfg.Discovery.MaxHosts),
		Lookup: discovery.Lookup,
		Discover: func(ctx context.Context, addrs []netip.Addr) []discovery.Result {
			return discovery.DiscoverProgress(ctx, addrs, cfg.Discovery.Concurrency, cfg.Discovery.Rate, probe,
				func(pass, done, total, printers int) {
					prog.set(progressState{Phase: "discover", Pass: pass, Done: done, Total: total, Printers: printers})
				})
		},
		Progress: func(done, total int) { prog.set(progressState{Phase: "read", Done: done, Total: total}) },
		Read:     conn.read,
		Logf:     logf,
	}
	if cfg.Server != "" {
		up, err := newSender(cfg.Server, cfg.AllowHTTP, sec.token, cfg.Proxy, sec.proxyPass)
		if err != nil {
			return err
		}
		if s.Queue, err = store.OpenQueue(filepath.Join(dataDir, "queue"), queueMaxReadings, queueMaxBytes); err != nil {
			return fmt.Errorf("file d'attente : %w", err)
		}
		f.Send = func(ctx context.Context, readings []printer.Reading) (int, error) {
			res, err := upload.Send(ctx, up, readings)
			report(res)
			return res.Sent, err
		}
		if n, _ := s.Queue.Len(); n > 0 {
			logf("%d relevé(s) en attente d'envoi depuis le dernier arrêt.", n)
		}
	}
	logf("printagent %s démarré. %s", version, describe(cfg, s.ArchiveDir))
	if err := agent.Run(ctx, s, f); err != nil {
		return err
	}
	logf("printagent arrêté.")
	return nil
}

// stateKey names the settings that decide which printers are found, so that a change of them
// starts with a new discovery. The community is in it, hashed with the rest.
func stateKey(cfg config.Config) string {
	b, _ := json.Marshal([]any{cfg.Targets, cfg.Exclude, cfg.Discovery.MaxHosts,
		cfg.SNMP.Version, cfg.SNMP.Community, cfg.SNMP.Port, cfg.SNMP.V3User})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// localPrefixes lists the networks of the machine, looked up at each discovery: they can come late
// after a boot, or change.
func localPrefixes(max int) func() ([]netip.Prefix, error) {
	return func() ([]netip.Prefix, error) {
		nets, err := discovery.LocalNetworks(max)
		if err != nil {
			return nil, err
		}
		out := make([]netip.Prefix, len(nets))
		for i, n := range nets {
			if n.Note != "" {
				logf("Réseau %s : %s.", n.Prefix, n.Note)
			}
			out[i] = n.Prefix
		}
		return out, nil
	}
}

// describe sums up the settings in one line of the log.
func describe(cfg config.Config, archiveDir string) string {
	targets := "réseau local de la machine"
	if len(cfg.Targets) > 0 {
		targets = strings.Join(cfg.Targets, ", ")
	}
	if len(cfg.Exclude) > 0 {
		targets += " (sauf " + strings.Join(cfg.Exclude, ", ") + ")"
	}
	platform := "aucune"
	if cfg.Server != "" {
		platform = cfg.Server
		if cfg.Proxy != "" {
			platform += " par le proxy " + cfg.Proxy
		}
	}
	archive := "aucune"
	if archiveDir != "" {
		archive = fmt.Sprintf("%d jour(s) dans %s", cfg.ArchiveDays, archiveDir)
	}
	return fmt.Sprintf("Cibles : %s. Relevés toutes les %s, recherche toutes les %s. Plateforme : %s. Archive : %s.",
		targets, config.FormatDuration(time.Duration(cfg.ReadInterval)), config.FormatDuration(time.Duration(cfg.DiscoverInterval)),
		platform, archive)
}

type uploadFlags struct {
	server    string
	tokenFile string
	allowHTTP bool
	proxy     string
}

func (f *uploadFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.server, "server", os.Getenv("PRINTAGENT_SERVER"), "adresse de la plateforme, par exemple https://printhub.exemple.fr")
	fs.StringVar(&f.tokenFile, "token-file", "", "fichier contenant le jeton de l'agent (sinon PRINTAGENT_TOKEN)")
	fs.BoolVar(&f.allowHTTP, "allow-http", false, "accepter une plateforme en http sur un réseau de test")
	fs.StringVar(&f.proxy, "proxy", os.Getenv("PRINTAGENT_PROXY"), "proxy pour joindre la plateforme, par exemple http://proxy.exemple.fr:3128 (mot de passe : PRINTAGENT_PROXY_PASS)")
}

// token reads the token of the agent from -token-file or PRINTAGENT_TOKEN, never from the command
// line, where the shell history and ps would show it.
func (f *uploadFlags) token() (string, error) {
	token := strings.TrimSpace(os.Getenv("PRINTAGENT_TOKEN"))
	if f.tokenFile != "" {
		data, err := os.ReadFile(f.tokenFile)
		if err != nil {
			return "", fmt.Errorf("jeton : %w", err)
		}
		token = strings.TrimSpace(string(data))
	}
	return token, nil
}

// sender returns a zero config without error when no server is given: nothing is sent then.
func (f *uploadFlags) sender() (upload.Config, error) {
	if f.server == "" {
		return upload.Config{}, nil
	}
	token, err := f.token()
	if err != nil {
		return upload.Config{}, err
	}
	return newSender(f.server, f.allowHTTP, token, f.proxy, os.Getenv("PRINTAGENT_PROXY_PASS"))
}

// newSender checks the platform address, the token and the proxy, and returns the upload settings.
func newSender(server string, allowHTTP bool, token, proxy, proxyPass string) (upload.Config, error) {
	endpoint, err := upload.Endpoint(server, allowHTTP)
	if err != nil {
		return upload.Config{}, err
	}
	if token == "" {
		return upload.Config{}, errors.New("jeton de l'agent manquant : PRINTAGENT_TOKEN ou -token-file")
	}
	cfg := upload.Config{Endpoint: endpoint, Token: token, Version: version, Retries: 3}
	if proxy != "" {
		if cfg.Proxy, err = upload.ProxyURL(proxy, proxyPass); err != nil {
			return upload.Config{}, err
		}
	}
	return cfg, nil
}

// deliver sends the readings when a server is given, and writes them out when asked to or when
// nothing is sent.
func deliver(ctx context.Context, uf *uploadFlags, path string, readings []printer.Reading, pretty bool) error {
	cfg, err := uf.sender()
	if err != nil {
		return err
	}
	if cfg.Endpoint == "" || path != "" {
		if err := output(path, readings, pretty); err != nil {
			return err
		}
	}
	if cfg.Endpoint == "" {
		return nil
	}
	res, err := upload.Send(ctx, cfg, readings)
	report(res)
	return err
}

func report(res upload.Result) {
	if res.Sent == 0 && len(res.Errors) == 0 {
		return
	}
	line := fmt.Sprintf("Envoyé à la plateforme : %d relevé(s), %d accepté(s), %d refusé(s)", res.Sent, res.Accepted, res.Rejected)
	if res.Ignored > 0 {
		line += fmt.Sprintf(", %d ignoré(s) (numéro de série sur liste noire)", res.Ignored)
	}
	logf("%s.", line)
	for i, e := range res.Errors {
		if i == 10 {
			logf("  ... et %d autre(s).", len(res.Errors)-10)
			break
		}
		logf("  relevé %d refusé : %s", e.Index+1, e.Message)
	}
}

// logOut receives the log: the error output in a terminal, a file for the service.
var logOut io.Writer = os.Stderr

func logf(format string, args ...any) {
	fmt.Fprintf(logOut, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
}

// parseArgs accepts options anywhere on the line: the standard flag package stops at the first address.
func parseArgs(fs *flag.FlagSet, args []string) []string {
	var positional []string
	for {
		_ = fs.Parse(args)
		args = fs.Args()
		if len(args) == 0 {
			return positional
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

// splitList reads an option that takes values separated by commas.
func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func output(path string, v any, pretty bool) error {
	if path == "" {
		return writeJSON(os.Stdout, v, pretty)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	// A full disk can show only when the file is closed.
	if err := errors.Join(writeJSON(f, v, pretty), f.Close()); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Écrit dans %s\n", path)
	return nil
}

func writeJSON(w io.Writer, v any, pretty bool) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if pretty {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
