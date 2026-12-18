package spec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

const maxBytes = 20 << 20

// Fetcher downloads documents over HTTP.
type Fetcher struct{ client, direct *http.Client }

func NewFetcher(timeout time.Duration) *Fetcher {
	c := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 5 {
				return errors.New("too many redirects")
			}
			if req.URL.Host != via[0].URL.Host {
				return fmt.Errorf("redirect to another host (%s) refused", req.URL.Host)
			}
			return nil
		},
	}
	direct := *c
	var dialer net.Dialer
	direct.Transport = &http.Transport{
		// Every pod is behind the same name: no connection can be reused.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, ctx.Value(addressKey{}).(string))
		},
	}
	return &Fetcher{client: c, direct: &direct}
}

type addressKey struct{}

// FetchFrom is like Fetch, but talks to one address whatever the name in the
// URL resolves to.
func (f *Fetcher) FetchFrom(ctx context.Context, url, address string) ([]byte, error) {
	return fetch(context.WithValue(ctx, addressKey{}, address), f.direct, url)
}

func (f *Fetcher) Fetch(ctx context.Context, url string) ([]byte, error) {
	return fetch(ctx, f.client, url)
}

func fetch(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, application/yaml, */*;q=0.5")
	req.Header.Set("User-Agent", "openapi-autoroute")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", url, res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBytes {
		return nil, fmt.Errorf("%s: document larger than %d MiB", url, maxBytes>>20)
	}
	return b, nil
}
