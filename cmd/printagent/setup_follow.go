package main

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"
)

// After an install or a change, the wizard follows the first round of the agent in its log, so
// that the window shows that it works (printers found, readings received by the platform) or why
// not, before it closes.

// The wait is bounded: a round on a large range can take longer, and goes on in the background.
const (
	firstRoundTimeout = 4 * time.Minute
	restartTimeout    = 2 * time.Minute
)

// readLogFrom returns the complete lines written to the log after offset, and the offset after them.
func readLogFrom(path string, offset int64) ([]string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, offset, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, offset, err
	}
	if info.Size() < offset {
		// Rotated: the log starts again.
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, err
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, offset, err
	}
	end := strings.LastIndexByte(string(data), '\n')
	if end < 0 {
		return nil, offset, nil
	}
	var lines []string
	for _, l := range strings.Split(string(data[:end]), "\n") {
		lines = append(lines, strings.TrimRight(l, "\r"))
	}
	return lines, offset + int64(end) + 1, nil
}

func logSize(path string) int64 {
	if info, err := os.Stat(path); err == nil {
		return info.Size()
	}
	return 0
}

// stripTime removes the date and time that start each line of the log.
func stripTime(line string) string {
	if len(line) > 20 && line[4] == '-' && line[13] == ':' && line[19] == ' ' {
		return line[20:]
	}
	return line
}

// follow shows the lines of the log from offset, until the readings are sent (or read, without a
// platform), the agent stops on an error, the time is up, or Enter is pressed. After an install,
// the first round includes the discovery of the printers; after an update or a change, the agent
// reads the printers it knows at once, and the wait is shorter.
func (w *wizard) follow(offset int64, withServer, first bool) {
	timeout := restartTimeout
	if first {
		timeout = firstRoundTimeout
		w.printf("\nPremier passage de l'agent, une à quelques minutes.\n")
	} else {
		w.printf("\nRedémarrage de l'agent.\n")
	}
	w.printf("Vous pouvez fermer cette fenêtre à tout moment : l'agent continue en arrière-plan.\n" +
		"Entrée arrête le suivi.\n\n")
	started := w.ops.now()
	deadline := started.Add(timeout)
	shown := 0 // length of the progress line on screen
	clear := func() {
		if shown > 0 {
			w.printf("\r%s\r", strings.Repeat(" ", shown))
			shown = 0
		}
	}
	defer clear()
	for w.ops.now().Before(deadline) {
		lines, next, err := w.ops.readLog(offset)
		if err == nil {
			offset = next
		}
		for _, l := range lines {
			l = stripTime(l)
			if l == "" || l == "printagent arrêté." {
				continue
			}
			clear()
			w.printf("  %s\n", l)
			var printers int
			switch {
			case strings.HasPrefix(l, "Arrêt sur erreur"):
				w.printf("\nL'agent s'est arrêté sur cette erreur. Relancez ce programme pour corriger le réglage en cause.\n")
				return
			case strings.HasPrefix(l, "Recherche terminée : "):
				fmt.Sscanf(strings.TrimPrefix(l, "Recherche terminée : "), "%d", &printers)
				if printers == 0 {
					w.printf("\nAucune imprimante n'a répondu. Vérifiez les plages d'adresses et la communauté SNMP : relancez\n" +
						"ce programme pour les changer. L'agent cherche à nouveau toutes les 4 heures.\n")
					return
				}
			case strings.HasPrefix(l, "Envoyé à la plateforme"):
				if first {
					w.printf("\nTout fonctionne : les relevés sont arrivés sur la plateforme. L'agent relève les imprimantes\n" +
						"toutes les heures, en arrière-plan, même après un redémarrage de la machine.\n")
				} else {
					w.printf("\nTout fonctionne : l'agent a redémarré et ses relevés sont arrivés sur la plateforme.\n")
				}
				return
			case strings.HasPrefix(l, "Envoi : "):
				w.printf("\nLes relevés sont faits mais pas encore envoyés : ils attendent sur la machine et partiront dès\n" +
					"que la plateforme répondra. Si le problème dure, relancez ce programme pour vérifier l'adresse.\n")
				return
			case strings.HasPrefix(l, "Relevé de ") && !withServer:
				w.printf("\nTout fonctionne : les relevés sont gardés sur cette machine, toutes les heures.\n")
				return
			}
		}
		if st, ok := w.ops.readProgress(); ok && !st.At.Before(started.Add(-time.Second)) &&
			w.ops.now().Sub(st.At) < 15*time.Second && st.Done < st.Total {
			line := "  " + progressLine(st)
			pad := max(0, shown-len([]rune(line)))
			w.printf("\r%s%s", line, strings.Repeat(" ", pad))
			shown = len([]rune(line)) + pad
		}
		if w.ops.wait(time.Second) {
			clear()
			w.printf("Suivi arrêté : l'agent continue en arrière-plan.\n")
			return
		}
	}
	clear()
	w.printf("\nLe passage n'est pas encore fini (grand réseau ou imprimantes lentes) : il continue en\n" +
		"arrière-plan. Les relevés apparaîtront sur la plateforme d'ici quelques minutes.\n")
}

// explainNetError adds what to check to a connection failure: name, firewall, proxy or certificate.
func explainNetError(err error) string {
	var dnsErr *net.DNSError
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var opErr *net.OpError
	switch {
	case errors.As(err, &dnsErr):
		return "Ce nom est introuvable : vérifiez l'adresse (faute de frappe ?) ou le DNS de cette machine."
	case errors.As(err, &unknownAuth), errors.As(err, &hostErr):
		return "Le certificat de la plateforme est refusé : un proxy ou un antivirus inspecte peut-être le HTTPS\n" +
			"de cette machine. Passez par le proxy de l'entreprise, ou demandez une exception pour cette adresse."
	case isTimeout(err):
		return "Pas de réponse : un pare-feu bloque peut-être la sortie HTTPS (port 443) de cette machine. Passez\n" +
			"par le proxy de l'entreprise s'il y en a un, ou demandez l'ouverture vers cette adresse."
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return "La connexion est refusée : vérifiez l'adresse et le port, ou qu'un pare-feu ne bloque pas la sortie."
	}
	return ""
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
