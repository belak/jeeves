package music

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"testing"
)

// transport carries every request of this package.
var transport = newTransport()

// newTransport keeps tests to servers on this machine, whatever address they
// are given or redirected to.
func newTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if !testing.Testing() {
		return t
	}
	// A proxy on this machine could pass requests on.
	t.Proxy = nil
	dial := t.DialContext
	t.DialContext = func(
		ctx context.Context, network, address string,
	) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		// Names are refused too, before they are looked up.
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return nil, fmt.Errorf("tests can't connect to %s: %w",
				host, errElsewhere)
		}
		return dial(ctx, network, address)
	}
	return t
}
