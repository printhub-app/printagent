package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/printhub-app/printagent/internal/config"
	"github.com/printhub-app/printagent/internal/discovery"
	"github.com/printhub-app/printagent/internal/service"
	"github.com/printhub-app/printagent/internal/upload"
)

// "printagent setup" is the guided install: a few questions in the console, then the service. It is
// what a double click on printagent.exe starts. When the service already exists, it changes its
// settings or updates it instead.

const setupUsage = `printagent setup [-config ...] [-data ...]

Installation guidée : pose quelques questions (adresse de la plateforme, jeton, plages d'adresses,
communauté SNMP), essaie la connexion à la plateforme, puis installe et démarre le service. Quand
le service existe déjà, propose de changer ses réglages ou de le mettre à jour.

C'est ce que lance un double-clic sur printagent.exe sous Windows ; il demande alors les droits
d'administrateur. Sous macOS et Linux : sudo printagent setup.
`

// errAborted ends the wizard when the input is closed (Ctrl+Z, Ctrl+D or a closed pipe).
var errAborted = errors.New("saisie interrompue, rien n'a été changé")

func runSetup(args []string) error {
	flags := flag.NewFlagSet("setup", flag.ExitOnError)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), setupUsage)
		flags.PrintDefaults()
	}
	cfgPath, dataDir := pathFlags(flags)
	if rest := parseArgs(flags, args); len(rest) > 0 {
		flags.Usage()
		return fmt.Errorf("argument inattendu : %s", rest[0])
	}
	if err := service.Supported(); err != nil {
		return err
	}
	switch relaunched, err := elevate(append([]string{"setup"}, args...)); {
	case err != nil:
		return err
	case relaunched:
		fmt.Println("L'installation continue dans la fenêtre ouverte avec les droits d'administrateur.")
		pauseOnExit = false
		return nil
	}
	w := &wizard{in: stdin, out: os.Stdout, cfgPath: *cfgPath, dataDir: *dataDir, ops: realOps(*cfgPath, *dataDir)}
	w.readSecret = func() (string, error) {
		fd := int(os.Stdin.Fd())
		if !term.IsTerminal(fd) || stdin.pending {
			return w.line()
		}
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(w.out)
		return strings.TrimSpace(string(b)), err
	}
	return w.run()
}

// setupOps are what the wizard does to the system; tests replace them.
type setupOps struct {
	installed func() (bool, error)
	status    func() (string, error)
	load      func() (config.Config, error)
	token     func() string
	install   func(cfg config.Config, sec secrets) (string, error)
	save      func(cfg config.Config, changes map[string]string) (restarted bool, err error)
	update    func() error
	uninstall func() error
	check     func(p platform) error
	localNets func() []string
	// installedVersion is the version of the program the service runs, "" when unknown.
	installedVersion func() string
	// runsInstalled tells whether this program is the one the service runs: nothing to update then.
	runsInstalled func() bool
	// logSize and readLog follow the log of the service; now and sleep pace it.
	logSize func() int64
	readLog func(offset int64) ([]string, int64, error)
	now     func() time.Time
	// readProgress returns where the round of the service stands.
	readProgress func() (progressState, bool)
	// wait waits d, and tells whether Enter was pressed meanwhile.
	wait func(d time.Duration) bool
}

func realOps(cfgPath, dataDir string) setupOps {
	bin := config.DefaultPaths().Bin
	logPath := filepath.Join(dataDir, "printagent.log")
	return setupOps{
		logSize: func() int64 { return logSize(logPath) },
		readLog: func(offset int64) ([]string, int64, error) { return readLogFrom(logPath, offset) },
		readProgress: func() (progressState, bool) {
			return readProgress(filepath.Join(dataDir, "progress.json"))
		},
		now:       time.Now,
		wait:      stdin.Enter,
		installed: service.Installed,
		status:    service.Status,
		load:      func() (config.Config, error) { return loadConfig(cfgPath) },
		token: func() string {
			t, _ := config.ReadSecret(filepath.Dir(cfgPath), config.TokenFile)
			return t
		},
		install: func(cfg config.Config, sec secrets) (string, error) {
			exe, err := installService(cfg, sec, cfgPath, dataDir)
			if err != nil {
				return "", err
			}
			return installSummary(cfg, exe, cfgPath, dataDir), nil
		},
		save: func(cfg config.Config, changes map[string]string) (bool, error) {
			return saveConfig(cfgPath, cfg, changes)
		},
		update:    func() error { return updateService(cfgPath, dataDir) },
		uninstall: service.Uninstall,
		check: func(p platform) error {
			up, err := newSender(p.server, p.allowHTTP, p.token, p.proxy, p.proxyPass)
			if err != nil {
				return err
			}
			return checkPlatform(up)
		},
		localNets: func() []string {
			nets, _ := discovery.LocalNetworks(config.Default().Discovery.MaxHosts)
			out := make([]string, len(nets))
			for i, n := range nets {
				out[i] = n.Prefix.String()
			}
			return out
		},
		installedVersion: func() string {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, bin, "version").Output()
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(out))
		},
		runsInstalled: func() bool {
			self, err := os.Executable()
			if err != nil {
				return false
			}
			a, err1 := os.Stat(self)
			b, err2 := os.Stat(bin)
			return err1 == nil && err2 == nil && os.SameFile(a, b)
		},
	}
}

// platform is where the readings go and how the agent gets there.
type platform struct {
	server    string
	allowHTTP bool
	token     string
	proxy     string
	proxyPass string
}

type wizard struct {
	in               *lineReader
	out              io.Writer
	readSecret       func() (string, error)
	ops              setupOps
	cfgPath, dataDir string
}

func (w *wizard) printf(format string, args ...any) { fmt.Fprintf(w.out, format, args...) }

// line reads one line of input, without its end.
func (w *wizard) line() (string, error) {
	s, err := w.in.Line()
	if err != nil && (s == "" || !errors.Is(err, io.EOF)) {
		if errors.Is(err, io.EOF) {
			return "", errAborted
		}
		return "", err
	}
	return strings.TrimSpace(s), nil
}

// ask shows a question, with the value kept on a plain Enter in brackets.
func (w *wizard) ask(question, def string) (string, error) {
	if def != "" {
		w.printf("%s [%s] : ", question, def)
	} else {
		w.printf("%s : ", question)
	}
	s, err := w.line()
	if err != nil {
		return "", err
	}
	if s == "" {
		return def, nil
	}
	return s, nil
}

// yes asks a yes or no question; def is the answer to a plain Enter.
func (w *wizard) yes(question string, def bool) (bool, error) {
	hint := "o/N"
	if def {
		hint = "O/n"
	}
	for {
		s, err := w.ask(question+" ("+hint+")", "")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(s) {
		case "":
			return def, nil
		case "o", "oui", "y", "yes":
			return true, nil
		case "n", "non", "no":
			return false, nil
		}
		w.printf("Répondez o (oui) ou n (non).\n")
	}
}

func (w *wizard) run() error {
	w.printf("printagent %s : installation de l'agent de relevé des imprimantes\n\n", version)
	installed, err := w.ops.installed()
	if err != nil {
		return err
	}
	if installed {
		return w.manage()
	}
	return w.install()
}

func (w *wizard) install() error {
	w.printf("L'agent relève, en lecture seule, les compteurs et les consommables des imprimantes du réseau,\n" +
		"et les envoie à la plateforme. Quatre questions, puis il s'installe en service et démarre avec la machine.\n\n")
	cfg := config.Default()
	p, err := w.askPlatform(platform{}, false, false)
	if err != nil {
		return err
	}
	if cfg.Targets, err = w.askTargets(nil); err != nil {
		return err
	}
	if cfg.SNMP.Community, err = w.askCommunity(cfg.SNMP.Community); err != nil {
		return err
	}
	cfg.Server, cfg.AllowHTTP, cfg.Proxy = p.server, p.allowHTTP, p.proxy
	if err := cfg.Validate(); err != nil {
		return err
	}

	w.printf("\nRécapitulatif\n%s\n", w.summary(cfg))
	ok, err := w.yes("Installer le service avec ces réglages ?", true)
	if err != nil {
		return err
	}
	if !ok {
		w.printf("Installation annulée, rien n'a été changé.\n")
		return nil
	}
	offset := w.ops.logSize()
	sum, err := w.ops.install(cfg, secrets{token: p.token, proxyPass: p.proxyPass})
	if err != nil {
		return err
	}
	w.printf("\n%s", sum)
	w.follow(offset, cfg.Server != "", true)
	w.printf("Pour changer un réglage plus tard, relancez ce programme.\n")
	return nil
}

func (w *wizard) summary(cfg config.Config) string {
	server := cfg.Server
	if server == "" {
		server = "aucune, les relevés restent sur cette machine"
	} else if cfg.Proxy != "" {
		server += " (par le proxy " + cfg.Proxy + ")"
	}
	targets := "réseau local de la machine"
	if nets := w.ops.localNets(); len(nets) > 0 {
		targets += " (" + strings.Join(nets, ", ") + ")"
	}
	if len(cfg.Targets) > 0 {
		targets = strings.Join(cfg.Targets, ", ")
	}
	return fmt.Sprintf("  Plateforme :        %s\n  Plages d'adresses : %s\n  Communauté SNMP :   %s\n",
		server, targets, cfg.SNMP.Community)
}

// askPlatform asks for the address of the platform and the token, then tries them, until they work
// or the person goes on without. With keepToken, a plain Enter keeps the token of cur. With
// tokenOnly, the address of cur stays and only the token is asked.
func (w *wizard) askPlatform(cur platform, keepToken, tokenOnly bool) (platform, error) {
	p := cur
	askAddr, askToken := !tokenOnly, true
	for {
		if askAddr {
			var err error
			if p, err = w.askAddress(p); err != nil {
				return platform{}, err
			}
			if p.server == "" {
				return p, nil
			}
			askAddr = false
		}
		if askToken {
			t, err := w.askToken(keepToken && p.token != "")
			if err != nil {
				return platform{}, err
			}
			if t != "" {
				p.token = t
			}
			askToken = false
		}

		w.printf("Essai de connexion à %s...\n", p.server)
		err := w.ops.check(p)
		if err == nil {
			w.printf("Connexion réussie, jeton accepté.\n\n")
			return p, nil
		}
		if errors.Is(err, upload.ErrUnauthorized) {
			w.printf("Le jeton est refusé par la plateforme (inconnu ou révoqué). Copiez-le à nouveau depuis la page\n" +
				"de l'agent sur la plateforme, ou créez-en un.\n")
			askToken, keepToken = true, false
			continue
		}
		w.printf("La connexion a échoué : %v\n", err)
		if hint := explainNetError(err); hint != "" {
			w.printf("%s\n", hint)
		}
		w.printf("  1. Réessayer (Entrée)\n  2. Changer l'adresse de la plateforme\n  3. Changer le jeton\n" +
			"  4. Passer par un proxy\n  5. Continuer sans connexion (le service réessaiera seul)\n")
		switch c, err := w.choice("Votre choix", 5); {
		case err != nil:
			return platform{}, err
		case c == 2:
			askAddr = true
		case c == 3:
			askToken, keepToken = true, false
		case c == 4:
			if p, err = w.askProxy(p); err != nil {
				return platform{}, err
			}
		case c == 5:
			w.printf("\n")
			return p, nil
		}
	}
}

// askAddress asks for the address of the platform. https:// is added when no scheme is given.
func (w *wizard) askAddress(p platform) (platform, error) {
	w.printf("Adresse de la plateforme : celle que vous ouvrez dans votre navigateur, par exemple\n" +
		"https://printhub.votre-domaine.fr. Laissez vide pour garder les relevés sur cette machine seulement.\n")
	for {
		s, err := w.ask("Adresse", p.server)
		if err != nil {
			return platform{}, err
		}
		if s == "" {
			ok, err := w.yes("Sans plateforme, les relevés restent sur cette machine. Continuer ainsi ?", false)
			if err != nil {
				return platform{}, err
			}
			if ok {
				return platform{}, nil
			}
			continue
		}
		server, err := normalizeServer(s)
		if err != nil {
			w.printf("%v\n", err)
			continue
		}
		// http accepted for this address before stays accepted.
		allowHTTP := p.allowHTTP && server == p.server
		if _, err := upload.Endpoint(server, allowHTTP); err != nil {
			if !strings.HasPrefix(server, "http://") {
				w.printf("%v\n", err)
				continue
			}
			ok, err := w.yes("Avec http, le jeton circule en clair. Accepter, seulement sur un réseau de test ?", false)
			if err != nil {
				return platform{}, err
			}
			if !ok {
				continue
			}
			allowHTTP = true
		}
		p.server, p.allowHTTP = server, allowHTTP
		return p, nil
	}
}

// normalizeServer adds https:// to an address given without scheme, and refuses the address of
// the examples, left as is by mistake.
func normalizeServer(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || strings.ContainsAny(u.Hostname(), " \t") {
		return "", fmt.Errorf("adresse illisible : %q (exemple : https://printhub.votre-domaine.fr)", s)
	}
	host := strings.ToLower(u.Hostname())
	for _, example := range []string{"exemple.fr", "exemple.com", "example.com", "example.org", "votre-domaine.fr"} {
		if host == example || strings.HasSuffix(host, "."+example) {
			return "", fmt.Errorf("%s est l'adresse d'exemple : indiquez celle de votre plateforme", u.Host)
		}
	}
	return strings.TrimRight(s, "/"), nil
}

func (w *wizard) askToken(keep bool) (string, error) {
	w.printf("Jeton de l'agent : affiché une seule fois sur la plateforme, à la création de l'agent. Collez-le\n" +
		"(clic droit ou Ctrl+V) puis appuyez sur Entrée ; rien ne s'affiche pendant la saisie.\n")
	for {
		if keep {
			w.printf("Jeton (Entrée pour garder le jeton actuel) : ")
		} else {
			w.printf("Jeton : ")
		}
		t, err := w.readSecret()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return "", errAborted
			}
			return "", err
		}
		t = strings.TrimSpace(t)
		switch {
		case t == "" && keep:
			w.printf("Jeton actuel gardé.\n")
			return "", nil
		case t == "":
			w.printf("Le jeton est nécessaire pour envoyer les relevés.\n")
		case strings.ContainsAny(t, " \t"):
			w.printf("Le jeton ne contient pas d'espace : collez-le à nouveau.\n")
		default:
			w.printf("Jeton reçu (%d caractère(s)).\n", len([]rune(t)))
			return t, nil
		}
	}
}

func (w *wizard) askProxy(p platform) (platform, error) {
	w.printf("Proxy pour joindre la plateforme, par exemple http://proxy.votre-domaine.fr:3128 (avec un\n" +
		"utilisateur : http://utilisateur@proxy.votre-domaine.fr:3128). Vide : pas de proxy.\n")
	for {
		s, err := w.ask("Proxy", p.proxy)
		if err != nil {
			return platform{}, err
		}
		if s == "" {
			p.proxy, p.proxyPass = "", ""
			return p, nil
		}
		u, err := upload.ProxyURL(s, "")
		if err != nil {
			w.printf("%v\n", err)
			continue
		}
		p.proxy, p.proxyPass = s, ""
		if u.User.Username() != "" {
			w.printf("Mot de passe du proxy (rien ne s'affiche) : ")
			pass, err := w.readSecret()
			if err != nil {
				return platform{}, err
			}
			p.proxyPass = pass
		}
		return p, nil
	}
}

// askTargets asks for the ranges to read; nil or empty is the local network of the machine.
func (w *wizard) askTargets(cur []string) ([]string, error) {
	local := "réseau local de la machine"
	if nets := w.ops.localNets(); len(nets) > 0 {
		local += " : " + strings.Join(nets, ", ")
	}
	w.printf("Plages d'adresses où chercher les imprimantes, séparées par des virgules ou des espaces, par\n"+
		"exemple 192.168.1.0/24, 10.0.5.10-10.0.5.50 ou 10.0.5.12. Entrée seule : %s.\n", local)
	def := ""
	if len(cur) > 0 {
		def = strings.Join(cur, ", ")
		w.printf("Tapez « local » pour revenir au réseau local de la machine.\n")
	}
	for {
		s, err := w.ask("Plages", def)
		if err != nil {
			return nil, err
		}
		if s == "" || strings.EqualFold(s, "local") {
			return []string{}, nil
		}
		specs := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\t' })
		if _, err := discovery.Parse(specs, config.Default().Discovery.MaxHosts); err != nil {
			w.printf("%v\n", err)
			continue
		}
		w.printf("\n")
		return specs, nil
	}
}

func (w *wizard) askCommunity(cur string) (string, error) {
	w.printf("Communauté SNMP des imprimantes : public, sauf si elle a été changée sur le parc. (Pour SNMPv3,\n" +
		"utilisez printagent service configure.)\n")
	for {
		s, err := w.ask("Communauté", cur)
		if err != nil {
			return "", err
		}
		if s != "" {
			w.printf("\n")
			return s, nil
		}
	}
}

// choice reads a number from 1 to n; a plain Enter gives 0.
func (w *wizard) choice(question string, n int) (int, error) {
	for {
		s, err := w.ask(question, "")
		if err != nil {
			return 0, err
		}
		if s == "" {
			return 0, nil
		}
		var c int
		if _, err := fmt.Sscan(s, &c); err == nil && c >= 0 && c <= n && fmt.Sprint(c) == s {
			return c, nil
		}
		w.printf("Tapez un chiffre de 1 à %d.\n", n)
	}
}

// manage changes the settings of an installed service, or updates or removes it.
func (w *wizard) manage() error {
	w.printf("Le service printagent est déjà installé sur cette machine.\n")
	for {
		cfg, cfgErr := w.ops.load()
		state, err := w.ops.status()
		if err != nil {
			state = err.Error()
		}
		w.printf("\n  Service :           %s\n", state)
		if v := w.ops.installedVersion(); v != "" {
			w.printf("  Version installée : %s (ce programme : %s)\n", v, version)
		}
		if cfgErr != nil {
			w.printf("  Configuration :     illisible (%v)\n", cfgErr)
		} else {
			w.printf("%s", w.summary(cfg))
		}
		canUpdate := !w.ops.runsInstalled()
		w.printf("\nQue voulez-vous faire ?\n")
		var actions []func(config.Config) error
		add := func(label string, fn func(config.Config) error) {
			actions = append(actions, fn)
			w.printf("  %d. %s\n", len(actions), label)
		}
		if cfgErr == nil {
			add("Changer l'adresse de la plateforme", w.changePlatform(false))
			add("Changer le jeton", w.changePlatform(true))
			add("Changer les plages d'adresses", w.changeTargets)
			add("Changer la communauté SNMP", w.changeCommunity)
		}
		if canUpdate {
			add(fmt.Sprintf("Mettre à jour le service avec ce programme (version %s)", version), w.update)
		}
		add("Désinstaller le service", w.uninstall)
		w.printf("  Entrée. Quitter\n")
		c, err := w.choice("Votre choix", len(actions))
		if err != nil {
			return err
		}
		if c == 0 {
			return nil
		}
		w.printf("\n")
		if err := actions[c-1](cfg); err != nil {
			if errors.Is(err, errAborted) || errors.Is(err, errUninstalled) {
				return ignoreUninstalled(err)
			}
			w.printf("Erreur : %v\n", err)
		}
	}
}

var errUninstalled = errors.New("uninstalled")

func ignoreUninstalled(err error) error {
	if errors.Is(err, errUninstalled) {
		return nil
	}
	return err
}

func (w *wizard) changePlatform(tokenOnly bool) func(config.Config) error {
	return func(cfg config.Config) error {
		cur := platform{server: cfg.Server, allowHTTP: cfg.AllowHTTP, proxy: cfg.Proxy, token: w.ops.token()}
		if tokenOnly && cur.server == "" {
			w.printf("Aucune plateforme n'est configurée : changez d'abord son adresse.\n")
			return nil
		}
		p, err := w.askPlatform(cur, true, tokenOnly)
		if err != nil {
			return err
		}
		cfg.Server, cfg.AllowHTTP, cfg.Proxy = p.server, p.allowHTTP, p.proxy
		changes := map[string]string{}
		if p.token != cur.token {
			changes[config.TokenFile] = p.token
		}
		if p.proxy != cur.proxy || p.proxyPass != "" {
			changes[config.ProxyPassFile] = p.proxyPass
		}
		return w.save(cfg, changes)
	}
}

func (w *wizard) changeTargets(cfg config.Config) error {
	t, err := w.askTargets(cfg.Targets)
	if err != nil {
		return err
	}
	cfg.Targets = t
	return w.save(cfg, nil)
}

func (w *wizard) changeCommunity(cfg config.Config) error {
	c, err := w.askCommunity(cfg.SNMP.Community)
	if err != nil {
		return err
	}
	cfg.SNMP.Community = c
	return w.save(cfg, nil)
}

func (w *wizard) save(cfg config.Config, changes map[string]string) error {
	if cfg.Server == "" && cfg.ArchiveDays == 0 {
		cfg.ArchiveDays = config.Default().ArchiveDays
	}
	offset := w.ops.logSize()
	restarted, err := w.ops.save(cfg, changes)
	if err != nil {
		return err
	}
	if restarted {
		w.printf("Configuration enregistrée, service redémarré.\n")
		w.follow(offset, cfg.Server != "", false)
	} else {
		w.printf("Configuration enregistrée.\n")
	}
	return nil
}

func (w *wizard) update(cfg config.Config) error {
	w.printf("Mise à jour du service en version %s (réglages et relevés gardés)...\n", version)
	offset := w.ops.logSize()
	if err := w.ops.update(); err != nil {
		return err
	}
	w.printf("Service mis à jour et redémarré.\n")
	w.follow(offset, cfg.Server != "", false)
	return nil
}

func (w *wizard) uninstall(config.Config) error {
	ok, err := w.yes("Arrêter et retirer le service ? Les relevés gardés et la configuration restent sur la machine.", false)
	if err != nil || !ok {
		return err
	}
	if err := w.ops.uninstall(); err != nil {
		return err
	}
	w.printf("Service printagent retiré. Ses fichiers restent dans %s.\n", filepath.Dir(w.cfgPath))
	return errUninstalled
}
