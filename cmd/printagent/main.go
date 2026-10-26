package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"printagent/internal/discovery"
	"printagent/internal/printer"
	"printagent/internal/snmp"
)

var version = "0.1.0-dev"

const usage = `printagent : relevé des imprimantes en SNMP, en lecture seule.

Commandes :
  printagent discover [options] [plage|adresse]...   trouver les imprimantes d'un réseau
  printagent read [options] <adresse>...             relever une ou plusieurs imprimantes (JSON)
  printagent read -replay <fichier.snmpwalk>         relire un relevé enregistré avec snmpwalk
  printagent scan [options] [plage|adresse]...       trouver puis relever les imprimantes (JSON)
  printagent version

Sans plage, discover et scan interrogent le réseau local de la machine.

Exemples :
  printagent discover
  printagent discover 192.168.1.0/24
  printagent scan -community public -o releve.json 192.168.1.0/24

Mots de passe SNMPv3 : variables d'environnement PRINTAGENT_V3_AUTH_PASS et PRINTAGENT_V3_PRIV_PASS.
« printagent <commande> -h » détaille les options.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "discover":
		err = runDiscover(ctx, args)
	case "read":
		err = runRead(ctx, args)
	case "scan":
		err = runScan(ctx, args)
	case "version", "-version", "--version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "erreur :", err)
		os.Exit(1)
	}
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
	fs.DurationVar(&f.timeout, "timeout", 2*time.Second, "délai d'attente d'une réponse")
	fs.IntVar(&f.retries, "retries", 1, "nouvelles tentatives par requête")
	fs.StringVar(&f.v3User, "v3-user", "", "utilisateur SNMPv3")
	fs.StringVar(&f.v3Level, "v3-level", "authPriv", "niveau SNMPv3 : noAuthNoPriv, authNoPriv ou authPriv")
	fs.StringVar(&f.v3Auth, "v3-auth", "SHA", "authentification SNMPv3 : MD5, SHA, SHA224, SHA256, SHA384, SHA512")
	fs.StringVar(&f.v3Priv, "v3-priv", "AES", "chiffrement SNMPv3 : DES, AES, AES192, AES256")
}

func (f *snmpFlags) validate() error {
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

func (f *snmpFlags) config(addr string, timeout time.Duration, retries int) snmp.Config {
	return snmp.Config{
		Address:   addr,
		Port:      uint16(f.port),
		Version:   f.version,
		Community: f.community,
		Timeout:   timeout,
		Retries:   retries,
		V3: snmp.V3Config{
			User:      f.v3User,
			Level:     f.v3Level,
			AuthProto: f.v3Auth,
			AuthPass:  os.Getenv("PRINTAGENT_V3_AUTH_PASS"),
			PrivProto: f.v3Priv,
			PrivPass:  os.Getenv("PRINTAGENT_V3_PRIV_PASS"),
		},
	}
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

func discover(ctx context.Context, sf *snmpFlags, df *scanFlags, specs []string) ([]discovery.Result, error) {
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
	addrs, err := discovery.Expand(specs, df.maxHosts)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "Recherche sur %d adresse(s)...\n", len(addrs))
	probe := func(ctx context.Context, addr string) (discovery.Result, bool) {
		c, err := snmp.Dial(ctx, sf.config(addr, df.probeTimeout, 0))
		if err != nil {
			return discovery.Result{}, false
		}
		defer c.Close()
		descr, name, isPrinter, err := printer.Probe(c)
		if err != nil {
			return discovery.Result{}, false
		}
		return discovery.Result{Address: addr, Printer: isPrinter, SysName: name, SysDescr: descr}, true
	}
	return discovery.Discover(ctx, addrs, df.concurrency, df.rate, probe), nil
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

	results, err := discover(ctx, &sf, &df, specs)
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
	sf.register(fs)
	replay := fs.String("replay", "", "relire un relevé enregistré avec snmpwalk -ObentU")
	out := fs.String("o", "", "écrire le JSON dans ce fichier")
	compact := fs.Bool("compact", false, "JSON sur une seule ligne")
	addrs := parseArgs(fs, args)

	var readings []printer.Reading
	if *replay != "" {
		c, err := snmp.OpenReplay(*replay)
		if err != nil {
			return err
		}
		readings = append(readings, printer.Read(c, "replay:"+filepath.Base(*replay), time.Now()))
	} else {
		if len(addrs) == 0 {
			return errors.New("indiquer au moins une adresse")
		}
		if err := sf.validate(); err != nil {
			return err
		}
		for _, addr := range addrs {
			readings = append(readings, readOne(ctx, &sf, addr))
		}
	}
	return output(*out, readings, !*compact)
}

func runScan(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("scan", flag.ExitOnError)
	var sf snmpFlags
	var df scanFlags
	sf.register(fs)
	df.register(fs)
	out := fs.String("o", "", "écrire le JSON dans ce fichier")
	compact := fs.Bool("compact", false, "JSON sur une seule ligne")
	specs := parseArgs(fs, args)
	if err := sf.validate(); err != nil {
		return err
	}

	results, err := discover(ctx, &sf, &df, specs)
	if err != nil {
		return err
	}
	readings := []printer.Reading{}
	for _, r := range results {
		if !r.Printer {
			continue
		}
		fmt.Fprintf(os.Stderr, "Relevé de %s...\n", r.Address)
		readings = append(readings, readOne(ctx, &sf, r.Address))
	}
	fmt.Fprintf(os.Stderr, "%d imprimante(s) relevée(s).\n", len(readings))
	return output(*out, readings, !*compact)
}

func readOne(ctx context.Context, sf *snmpFlags, addr string) printer.Reading {
	c, err := snmp.Dial(ctx, sf.config(addr, sf.timeout, sf.retries))
	if err != nil {
		return printer.Reading{Address: addr, CollectedAt: time.Now().UTC(), Counters: []printer.Counter{},
			Supplies: []printer.Supply{}, Warnings: []string{err.Error()}}
	}
	defer c.Close()
	return printer.Read(c, addr, time.Now())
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

func output(path string, v any, pretty bool) error {
	if path == "" {
		return writeJSON(os.Stdout, v, pretty)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := writeJSON(f, v, pretty); err != nil {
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
