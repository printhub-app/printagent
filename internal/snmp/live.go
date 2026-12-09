package snmp

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/gosnmp/gosnmp"
)

type Config struct {
	Address   string
	Port      uint16
	Version   string
	Community string
	Timeout   time.Duration
	Retries   int
	V3        V3Config
}

type V3Config struct {
	User      string
	Level     string
	AuthProto string
	AuthPass  string
	PrivProto string
	PrivPass  string
}

var authProtocols = map[string]gosnmp.SnmpV3AuthProtocol{
	"":       gosnmp.SHA,
	"MD5":    gosnmp.MD5,
	"SHA":    gosnmp.SHA,
	"SHA224": gosnmp.SHA224,
	"SHA256": gosnmp.SHA256,
	"SHA384": gosnmp.SHA384,
	"SHA512": gosnmp.SHA512,
}

var privProtocols = map[string]gosnmp.SnmpV3PrivProtocol{
	"":        gosnmp.AES,
	"DES":     gosnmp.DES,
	"AES":     gosnmp.AES,
	"AES192":  gosnmp.AES192,
	"AES256":  gosnmp.AES256,
	"AES192C": gosnmp.AES192C,
	"AES256C": gosnmp.AES256C,
}

type live struct {
	g    *gosnmp.GoSNMP
	bulk bool
}

func Dial(ctx context.Context, cfg Config) (Client, error) {
	g := &gosnmp.GoSNMP{
		Context:        ctx,
		Target:         cfg.Address,
		Port:           cfg.Port,
		Community:      cfg.Community,
		Timeout:        cfg.Timeout,
		Retries:        cfg.Retries,
		MaxOids:        gosnmp.MaxOids,
		MaxRepetitions: 10,
	}
	switch cfg.Version {
	case "1":
		g.Version = gosnmp.Version1
	case "", "2c":
		g.Version = gosnmp.Version2c
	case "3":
		if err := configureV3(g, cfg.V3); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported SNMP version %q", cfg.Version)
	}
	if err := g.Connect(); err != nil {
		return nil, err
	}
	return &live{g: g, bulk: g.Version != gosnmp.Version1}, nil
}

func configureV3(g *gosnmp.GoSNMP, v V3Config) error {
	if v.User == "" {
		return errors.New("SNMPv3 needs a user name")
	}
	usm := &gosnmp.UsmSecurityParameters{UserName: v.User}
	switch strings.ToLower(v.Level) {
	case "noauthnopriv":
		g.MsgFlags = gosnmp.NoAuthNoPriv
	case "authnopriv":
		g.MsgFlags = gosnmp.AuthNoPriv
	case "", "authpriv":
		g.MsgFlags = gosnmp.AuthPriv
	default:
		return fmt.Errorf("unknown SNMPv3 level %q", v.Level)
	}
	if g.MsgFlags != gosnmp.NoAuthNoPriv {
		proto, ok := authProtocols[strings.ToUpper(v.AuthProto)]
		if !ok {
			return fmt.Errorf("unknown SNMPv3 authentication protocol %q", v.AuthProto)
		}
		usm.AuthenticationProtocol = proto
		usm.AuthenticationPassphrase = v.AuthPass
	}
	if g.MsgFlags == gosnmp.AuthPriv {
		proto, ok := privProtocols[strings.ToUpper(v.PrivProto)]
		if !ok {
			return fmt.Errorf("unknown SNMPv3 privacy protocol %q", v.PrivProto)
		}
		usm.PrivacyProtocol = proto
		usm.PrivacyPassphrase = v.PrivPass
	}
	g.Version = gosnmp.Version3
	g.SecurityModel = gosnmp.UserSecurityModel
	g.SecurityParameters = usm
	return nil
}

func (c *live) Get(oids ...string) ([]PDU, error) {
	if err := check(oids...); err != nil {
		return nil, err
	}
	return getEach(c.g.Get, oids)
}

// getEach asks for oids in one request. SNMPv1 answers a request with a single missing object by
// an error for the whole request: the objects are then asked one by one, so that the others are
// not lost with it (the colour page count, missing on a monochrome HP, would hide the black one).
func getEach(get func([]string) (*gosnmp.SnmpPacket, error), oids []string) ([]PDU, error) {
	pkt, err := get(oids)
	if err != nil {
		return nil, err
	}
	if pkt.Error == gosnmp.NoSuchName {
		out := make([]PDU, len(oids))
		for i, o := range oids {
			out[i] = PDU{OID: normalize(o)}
			if len(oids) == 1 {
				continue
			}
			one, err := getEach(get, oids[i:i+1])
			if err != nil {
				return nil, err
			}
			out[i] = one[0]
		}
		return out, nil
	}
	if pkt.Error != gosnmp.NoError {
		return nil, fmt.Errorf("SNMP error %v", pkt.Error)
	}
	out := make([]PDU, 0, len(pkt.Variables))
	for _, v := range pkt.Variables {
		out = append(out, convert(v))
	}
	return out, nil
}

func (c *live) GetNext(oid string) (PDU, error) {
	if err := check(oid); err != nil {
		return PDU{}, err
	}
	pkt, err := c.g.GetNext([]string{oid})
	if err != nil {
		return PDU{}, err
	}
	if pkt.Error != gosnmp.NoError || len(pkt.Variables) == 0 {
		return PDU{OID: normalize(oid)}, nil
	}
	return convert(pkt.Variables[0]), nil
}

func (c *live) Walk(root string, fn func(PDU) error) error {
	if err := check(root); err != nil {
		return err
	}
	last, n := "", 0
	deliver := func(p PDU) error {
		if n++; n > MaxWalk {
			return fmt.Errorf("%w: %s", ErrWalkTooLong, root)
		}
		last = p.OID
		return fn(p)
	}
	if c.bulk {
		err := c.g.BulkWalk(root, func(v gosnmp.SnmpPDU) error { return deliver(convert(v)) })
		if err == nil || !isTimeout(err) {
			return err
		}
		// Some printers never answer GETBULK (Brother MFC-L5750DW), others answer too slowly when a
		// table is large (HP Color LaserJet E67660): go on one object at a time, from where it stopped.
		c.bulk = false
	}
	return c.walkNext(root, last, deliver)
}

// MaxWalk bounds the objects of one walk. The largest printer tables hold a few hundred; a device
// that keeps answering with new objects, broken or hostile, would otherwise hold the agent forever.
var MaxWalk = 10_000

var ErrWalkTooLong = errors.New("walk stopped: too many objects")

func (c *live) walkNext(root, from string, fn func(PDU) error) error {
	prefix := normalize(root) + "."
	oid := normalize(root)
	if from != "" {
		oid = from
	}
	for {
		pkt, err := c.g.GetNext([]string{oid})
		if err != nil {
			return err
		}
		if pkt.Error != gosnmp.NoError || len(pkt.Variables) == 0 {
			return nil
		}
		p := convert(pkt.Variables[0])
		if p.Missing() || !strings.HasPrefix(p.OID, prefix) || !increasing(oid, p.OID) {
			return nil
		}
		if err := fn(p); err != nil {
			return err
		}
		oid = p.OID
	}
}

// increasing guards against agents that answer GETNEXT with the same or an earlier OID.
func increasing(prev, next string) bool {
	a, okA := parseOID(prev)
	b, okB := parseOID(next)
	return okA && okB && compareOID(b, a) > 0
}

func isTimeout(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(err.Error()), "timeout")
}

func (c *live) Close() error {
	if c.g.Conn == nil {
		return nil
	}
	return c.g.Conn.Close()
}

func convert(v gosnmp.SnmpPDU) PDU {
	p := PDU{OID: normalize(v.Name)}
	switch v.Type {
	case gosnmp.OctetString:
		p.Kind = KindString
		p.Bytes, _ = v.Value.([]byte)
	case gosnmp.Integer, gosnmp.Counter32, gosnmp.Gauge32, gosnmp.TimeTicks, gosnmp.Counter64, gosnmp.Uinteger32:
		p.Kind = KindInt
		p.Int = toInt64(v.Value)
	case gosnmp.ObjectIdentifier:
		p.Kind = KindOID
		p.Text = normalize(fmt.Sprint(v.Value))
	case gosnmp.NoSuchObject, gosnmp.NoSuchInstance, gosnmp.EndOfMibView, gosnmp.Null:
		p.Kind = KindMissing
	default:
		p.Kind = KindOther
		p.Text = fmt.Sprint(v.Value)
	}
	return p
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case uint:
		return clampUint(uint64(n))
	case uint32:
		return int64(n)
	case uint64:
		return clampUint(n)
	}
	return 0
}

func clampUint(n uint64) int64 {
	if n > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(n)
}
