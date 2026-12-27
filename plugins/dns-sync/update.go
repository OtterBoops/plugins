package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/miekg/dns"
)

type (
	server struct {
		conn   net.Conn
		client *dns.Client
		cfg    settings
		id     uuid.UUID
	}

	// rejection is an authenticated answer that affects one name. Other names can still sync.
	rejection struct {
		State  string
		Detail string
	}
)

const recordTTL = 60

var (
	errNotAuth = errors.New("got NOTAUTH from the server, check the zone and the key")
	errNoZone  = rejection{State: noZone}
)

func (r rejection) Error() string { return cmp.Or(r.Detail, r.State) }

// dial uses TCP. A lost UDP reply would leave the result of an update unknown.
func dial(ctx context.Context, cfg settings, id uuid.UUID) (*server, error) {
	client := &dns.Client{
		Net:        "tcp",
		Timeout:    5 * time.Second,
		TsigSecret: map[string]string{cfg.Key: cfg.Secret},
	}
	conn, err := client.DialContext(ctx, cfg.Server)
	if err != nil {
		return nil, fmt.Errorf("connect to DNS server: %w", err)
	}
	return &server{
		conn:   conn.Conn,
		client: client,
		cfg:    cfg,
		id:     id,
	}, nil
}

// publish follows the conflict rules of RFC 4703. Only a name with this machine's DHCID is ever changed.
// Prerequisites make each step atomic on the server, so records from anyone else stay untouched.
func (s *server) publish(ctx context.Context, item record) error {
	name := item.Name
	zone, err := s.zone(ctx, name)
	if err != nil {
		return err
	}
	// An update without changes tests the current records and leaves the zone serial alone.
	check := new(dns.Msg).SetUpdate(zone)
	check.Used(append(values(item), s.dhcid(name)))
	for _, rrtype := range managed(name) {
		if !slices.ContainsFunc(values(item), func(rr dns.RR) bool { return rr.Header().Rrtype == rrtype }) {
			check.RRsetNotUsed(sets(name, rrtype))
		}
	}
	if rcode, checkErr := s.send(ctx, check); checkErr != nil || rcode == dns.RcodeSuccess {
		return checkErr
	}

	replace := new(dns.Msg).SetUpdate(zone)
	replace.Used([]dns.RR{s.dhcid(name)})
	replace.RemoveRRset(sets(name, managed(name)...))
	replace.Insert(values(item))
	rcode, err := s.send(ctx, replace)
	if err != nil || rcode != dns.RcodeNXRrset {
		return result(rcode, err)
	}

	create := new(dns.Msg).SetUpdate(zone)
	create.NameNotUsed(sets(name, dns.TypeANY))
	create.Insert(append(values(item), s.dhcid(name)))
	rcode, err = s.send(ctx, create)
	if err != nil || rcode != dns.RcodeYXDomain {
		return result(rcode, err)
	}

	marked := new(dns.Msg).SetUpdate(zone)
	marked.RRsetUsed(sets(name, dns.TypeDHCID))
	rcode, err = s.send(ctx, marked)
	if err == nil && rcode == dns.RcodeSuccess {
		return rejection{State: exists, Detail: otherMachine}
	}
	if err == nil && rcode == dns.RcodeNXRrset {
		return rejection{State: exists}
	}
	return result(rcode, err)
}

func (s *server) withdraw(ctx context.Context, name string) error {
	zone, err := s.zone(ctx, name)
	if errors.Is(err, errNoZone) {
		return nil
	}
	if err != nil {
		return err
	}
	if isReverse(name) {
		// The server may never have accepted this record. Without this check, a refused removal would be retried forever.
		reply, lookupErr := s.exchange(ctx, query(name, dns.TypeDHCID))
		if lookupErr != nil || !slices.ContainsFunc(reply.Answer, func(rr dns.RR) bool { return dns.IsDuplicate(rr, s.dhcid(name)) }) {
			return lookupErr
		}
	}
	remove := new(dns.Msg).SetUpdate(zone)
	remove.Used([]dns.RR{s.dhcid(name)})
	remove.RemoveRRset(sets(name, append(managed(name), dns.TypeDHCID)...))
	rcode, err := s.send(ctx, remove)
	if err == nil && rcode == dns.RcodeNXRrset {
		return nil // Already gone, or someone else owns the name now.
	}
	return result(rcode, err)
}

// zone derives the zone from the name, so names from an earlier zone can still be withdrawn.
// Reverse zones can start at any label, so the server is asked for the SOA record above the name.
func (s *server) zone(ctx context.Context, name string) (string, error) {
	if !isReverse(name) {
		_, zone, _ := strings.Cut(name, ".")
		return zone, nil
	}
	reply, err := s.exchange(ctx, query(name, dns.TypeSOA))
	if err != nil {
		return "", err
	}
	if reply.Rcode == dns.RcodeServerFailure {
		return "", result(reply.Rcode, nil)
	}
	for _, rr := range slices.Concat(reply.Answer, reply.Ns) {
		soa, ok := rr.(*dns.SOA)
		// BIND answers for private ranges without a zone from built-in empty zones (RFC 6303), which cannot be updated.
		if ok && reply.Authoritative && dns.IsSubDomain(soa.Hdr.Name, name) && soa.Mbox != "." && soa.Mbox != "nobody.invalid." {
			return soa.Hdr.Name, nil
		}
	}
	return "", errNoZone
}

func (s *server) send(ctx context.Context, msg *dns.Msg) (int, error) {
	reply, err := s.exchange(ctx, msg)
	if err != nil {
		return 0, err
	}
	return reply.Rcode, nil
}

func (s *server) exchange(ctx context.Context, msg *dns.Msg) (*dns.Msg, error) {
	msg.SetTsig(s.cfg.Key, s.cfg.Algorithm, 300, time.Now().Unix())
	// A reused dns.Conn mixes the previous signature into the next one. RFC 8945 signs each request on its own.
	reply, _, err := s.client.ExchangeWithConnContext(ctx, msg, &dns.Conn{Conn: s.conn})
	if reply != nil {
		if sig := reply.IsTsig(); sig != nil && sig.Error != dns.RcodeSuccess {
			return nil, fmt.Errorf("server rejected TSIG key %s with %s", s.cfg.Key, dns.RcodeToString[int(sig.Error)])
		}
		// Servers may leave these replies unsigned. They never count as success.
		if msg.Opcode == dns.OpcodeQuery && (reply.Rcode == dns.RcodeRefused || reply.Rcode == dns.RcodeNotAuth) {
			return nil, errNoZone
		}
		if reply.Rcode == dns.RcodeNotAuth {
			return nil, errNotAuth
		}
	}
	if err != nil {
		return nil, err
	}
	// The library verifies a signature only when there is one.
	if reply.IsTsig() == nil {
		return nil, errors.New("server sent an unsigned " + dns.RcodeToString[reply.Rcode] + " reply")
	}
	return reply, nil
}

// dhcid follows RFC 4701: identifier type 2 (DUID), digest type 1 (SHA-256), then the digest of the DUID and the name.
func (s *server) dhcid(name string) dns.RR {
	wire := make([]byte, 255)
	end, _ := dns.PackDomainName(name, wire, 0, nil, false) // The name was validated before.
	digest := sha256.Sum256(slices.Concat([]byte{0, 4}, s.id[:], wire[:end]))
	return &dns.DHCID{
		Hdr:    header(name, dns.TypeDHCID),
		Digest: base64.StdEncoding.EncodeToString(append([]byte{0, 2, 1}, digest[:]...)),
	}
}

// query asks for the server's own data. It must not search the internet for a zone.
func query(name string, rrtype uint16) *dns.Msg {
	return &dns.Msg{
		Id:       dns.Id(),
		Question: []dns.Question{{Name: name, Qtype: rrtype, Qclass: dns.ClassINET}},
	}
}

func isReverse(name string) bool {
	return dns.IsSubDomain("in-addr.arpa.", name) || dns.IsSubDomain("ip6.arpa.", name)
}

// managed lists the record types the plugin sets on a name. Keys may be limited to these types.
func managed(name string) []uint16 {
	if isReverse(name) {
		return []uint16{dns.TypePTR}
	}
	return []uint16{dns.TypeA, dns.TypeAAAA}
}

func result(rcode int, err error) error {
	if err != nil || rcode == dns.RcodeSuccess {
		return err
	}
	if rcode == dns.RcodeRefused {
		return rejection{State: refused}
	}
	return rejection{State: failed, Detail: dns.RcodeToString[rcode]}
}

func header(name string, rrtype uint16) dns.RR_Header {
	return dns.RR_Header{
		Name:   name,
		Rrtype: rrtype,
		Class:  dns.ClassINET,
		Ttl:    recordTTL,
	}
}

func sets(name string, types ...uint16) []dns.RR {
	rrs := make([]dns.RR, 0, len(types))
	for _, rrtype := range types {
		rrs = append(rrs, &dns.ANY{Hdr: header(name, rrtype)})
	}
	return rrs
}

// values returns new records on every call because dns.Msg.Used clears their TTL.
func values(item record) []dns.RR {
	if item.Target != "" {
		return []dns.RR{&dns.PTR{Hdr: header(item.Name, dns.TypePTR), Ptr: item.Target}}
	}
	rrs := make([]dns.RR, 0, len(item.Addresses)+1)
	for _, addr := range item.Addresses {
		if addr.Is4() {
			rrs = append(rrs, &dns.A{Hdr: header(item.Name, dns.TypeA), A: addr.AsSlice()})
		} else {
			rrs = append(rrs, &dns.AAAA{Hdr: header(item.Name, dns.TypeAAAA), AAAA: addr.AsSlice()})
		}
	}
	return rrs
}
