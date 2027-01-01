package fetch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"testing"
)

// ErrElsewhere means that a request would go to a server that it may not.
var ErrElsewhere = errors.New("it points to another server")

// transport carries every request.
var transport = newTransport()

// Transport is for clients that need something else than Client. In a test, it
// refuses to connect to anything but this machine.
func Transport() http.RoundTripper { return transport }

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
				host, ErrElsewhere)
		}
		return dial(ctx, network, address)
	}
	return t
}
