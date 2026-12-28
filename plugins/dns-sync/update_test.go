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

func fakeServer(t *testing.T, handler dns.HandlerFunc) *server {
	t.Helper()
	const secret = "c2VjcmV0"
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fake := &dns.Server{
		Listener:      listener,
		TsigSecret:    map[string]string{"key.": secret},
		MsgAcceptFunc: func(dns.Header) dns.MsgAcceptAction { return dns.MsgAccept }, // The default refuses updates.
		Handler:       handler,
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
	t.Cleanup(func() { _ = srv.conn.Close() })
	return srv
}

func TestPublish(t *testing.T) {
	tests := []struct {
		name    string
		want    rejection
		answers []int
	}{
		{name: "unused name", answers: []int{dns.RcodeSuccess}},
		{name: "own name", answers: []int{dns.RcodeYXDomain, dns.RcodeSuccess}},
		{name: "name of another machine", answers: []int{dns.RcodeYXDomain, dns.RcodeNXRrset, dns.RcodeSuccess}, want: rejection{State: exists, Detail: otherMachine}},
		{name: "name without DHCID", answers: []int{dns.RcodeYXDomain, dns.RcodeNXRrset, dns.RcodeNXRrset}, want: rejection{State: exists}},
		{name: "refused", answers: []int{dns.RcodeRefused}, want: rejection{State: refused}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			answers := make(chan int, len(tt.answers))
			for _, rcode := range tt.answers {
				answers <- rcode
			}
			srv := fakeServer(t, func(w dns.ResponseWriter, req *dns.Msg) {
				select {
				case rcode := <-answers:
					reply := new(dns.Msg).SetRcode(req, rcode)
					reply.SetTsig("key.", dns.HmacSHA256, 300, time.Now().Unix())
					_ = w.WriteMsg(reply)
				default:
					t.Error("sent more messages than expected")
					_ = w.Close()
				}
			})
			err := srv.publish(t.Context(), record{Name: "a.lan.", Addresses: []netip.Addr{netip.MustParseAddr("192.0.2.1")}})
			if got, _ := errors.AsType[rejection](err); got != tt.want || (err == nil) != (tt.want == rejection{}) {
				t.Errorf("got %v, want %v", err, tt.want)
			}
			if len(answers) > 0 {
				t.Errorf("%d expected messages were not sent", len(answers))
			}
		})
	}
}

func TestSettled(t *testing.T) {
	current := status{Records: []record{
		{Name: "synced", State: synced},
		{Name: "taken", State: exists},
		{Name: "no zone", State: noZone},
		{Name: "moved", State: exists, Detail: otherMachine},
		{Name: "failed", State: failed},
	}}
	if got := current.settled(false); len(got) != 3 || got["synced"].Name == "" || got["taken"].Name == "" || got["no zone"].Name == "" {
		t.Errorf("before the retry: %v", got)
	}
	if got := current.settled(true); len(got) != 1 || got["synced"].Name == "" {
		t.Errorf("at the retry: %v", got)
	}
}
