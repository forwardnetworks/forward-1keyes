package dns_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/forwardnetworks/forward-1keyes/src/adapters/dns"
)

// A lookup error ends up in the plan, whose digest must be the same on every
// machine: it must not name the resolver address of the host it ran on.
func TestALookupErrorNamesNoResolverAddress(t *testing.T) {
	r, err := dns.New(dns.Config{Server: "10.9.8.7:53", Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("refused")
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Lookup(context.Background(), "web.lab.test")
	if err == nil {
		t.Fatal("expected an error")
	}
	if msg := err.Error(); !strings.Contains(msg, "web.lab.test") || strings.Contains(msg, " on ") || strings.Contains(msg, ":53") {
		t.Errorf("the error must name the host but no server: %q", msg)
	}
	var de *net.DNSError
	if !errors.As(err, &de) {
		t.Fatalf("the error should still be a *net.DNSError: %T", err)
	}
	if de.Server != "" || de.Name != "web.lab.test" {
		t.Errorf("server %q name %q", de.Server, de.Name)
	}
	// Nothing of the failed socket call: no addresses, no source port.
	if strings.Contains(de.Err, "->") || strings.Contains(de.Err, "127.") || strings.Contains(de.Err, "10.9.8.7") {
		t.Errorf("the failure names addresses: %q", de.Err)
	}
}
