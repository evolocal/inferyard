package community

import (
	"net/http"
	"time"
)

var (
	sharedHTTPTransport        = newCommunityHTTPTransport()
	defaultCommunityHTTPClient = &http.Client{Timeout: 20 * time.Second, Transport: sharedHTTPTransport}
	defaultStorageHTTPClient   = &http.Client{Timeout: 30 * time.Second, Transport: sharedHTTPTransport}
	defaultFeedbackHTTPClient  = &http.Client{Timeout: 60 * time.Second, Transport: sharedHTTPTransport}
)

func newCommunityHTTPTransport() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr := base.Clone()
		tr.MaxIdleConns = 32
		tr.MaxIdleConnsPerHost = 16
		tr.IdleConnTimeout = 90 * time.Second
		return tr
	}
	return &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	}
}

func resolveCommunityHTTPClient(client, fallback *http.Client) *http.Client {
	if client != nil {
		return client
	}
	return fallback
}
