package main

import (
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
	"uuid"

	"github.com/miekg/dns"
)

func TestPointers(t *testing.T) {
	addr := netip.MustParseAddr
	got := pointers(map[string]record{
		"a.lan.": {Name: "a.lan.", State: synced, Addresses: []netip.Addr{addr("192.0.2.1"), addr("2001:db8::1")}},
		"b.lan.": {Name: "b.lan.", State: synced, Addresses: []netip.Addr{addr("192.0.2.9")}},
		"c.lan.": {Name: "c.lan.", State: synced, Addresses: []netip.Addr{addr("192.0.2.9")}},
		"d.lan.": {Name: "d.lan.", State: exists, Addresses: []netip.Addr{addr("192.0.2.4")}},
	})
	want := []string{
		"1.2.0.192.in-addr.arpa.",
		"1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6.arpa.",
	}
	if len(got) != len(want) {
		t.Errorf("got %d records, want %d: %v", len(got), len(want), got)
	}
	for _, name := range want {
		if got[name].Target != "a.lan." {
			t.Errorf("%s points to %q", name, got[name].Target)
		}
	}
}

func TestReverseZone(t *testing.T) {
	const secret = "c2VjcmV0"
	soa := func(zone, mbox string) dns.RR {
		return &dns.SOA{
			Hdr:  header(zone, dns.TypeSOA),
			Ns:   "ns.lan.",
			Mbox: mbox,
		}
	}
	tests := []struct {
		soa           dns.RR
		name          string
		want          string
		authoritative bool
	}{
		{name: "octet zone", authoritative: true, soa: soa("168.192.in-addr.arpa.", "admin.lan."), want: "168.192.in-addr.arpa."},
		{name: "built-in empty zone", authoritative: true, soa: soa("168.192.in-addr.arpa.", ".")},
		{name: "cached answer", soa: soa("in-addr.arpa.", "admin.lan.")},
		{name: "unrelated zone", authoritative: true, soa: soa("10.in-addr.arpa.", "admin.lan.")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			fake := &dns.Server{
				Listener:   listener,
				TsigSecret: map[string]string{"key.": secret},
				Handler: dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
					reply := new(dns.Msg).SetRcode(req, dns.RcodeNameError)
					reply.Authoritative = tt.authoritative
					reply.Ns = []dns.RR{tt.soa}
					reply.SetTsig("key.", dns.HmacSHA256, 300, time.Now().Unix())
					_ = w.WriteMsg(reply)
				}),
			}
			go func() { _ = fake.ActivateAndServe() }()
			t.Cleanup(func() { _ = fake.Shutdown() })

			srv, err := dial(t.Context(), settings{
				Server:    listener.Addr().String(),
				Key:       "key.",
				Secret:    secret,
				Algorithm: dns.HmacSHA256,
			}, uuid.New())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = srv.conn.Close() }()
			got, err := srv.zone(t.Context(), "20.1.168.192.in-addr.arpa.")
			if rejected, _ := errors.AsType[rejection](err); got != tt.want || (tt.want == "") != (rejected.State == noZone) {
				t.Errorf("got %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}
