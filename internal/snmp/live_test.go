package snmp

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
)

// endlessAgent answers every GETNEXT with an object one level below the one asked for: a table that
// never ends, as a broken or hostile device could send.
func endlessAgent(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			req, err := gosnmp.Default.SnmpDecodePacket(buf[:n])
			if err != nil || len(req.Variables) == 0 {
				continue
			}
			resp := *req
			resp.PDUType = gosnmp.GetResponse
			resp.Variables = []gosnmp.SnmpPDU{{Name: req.Variables[0].Name + ".1", Type: gosnmp.Integer, Value: 1}}
			out, err := resp.MarshalMsg()
			if err == nil {
				conn.WriteToUDP(out, from)
			}
		}
	}()
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestWalkStopsOnAnEndlessTable(t *testing.T) {
	agent := endlessAgent(t)
	defer func(n int) { MaxWalk = n }(MaxWalk)
	MaxWalk = 50
	c, err := Dial(context.Background(), Config{
		Address: "127.0.0.1", Port: uint16(agent.LocalAddr().(*net.UDPAddr).Port),
		Version: "1", Community: "public", Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	seen := 0
	err = c.Walk("1.3.6.1.2.1.43.11", func(PDU) error { seen++; return nil })
	if !errors.Is(err, ErrWalkTooLong) || seen != 50 {
		t.Errorf("walk should stop after 50 objects: seen=%d err=%v", seen, err)
	}
}
