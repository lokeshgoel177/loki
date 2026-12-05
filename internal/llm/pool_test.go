package llm

import "testing"

func TestSharedHTTPTransport_Singleton(t *testing.T) {
	c1 := NewPooledHTTPClient()
	c2 := NewPooledHTTPClient()

	if c1.Transport != c2.Transport {
		t.Fatalf("expected pooled clients to share the same http.Transport instance")
	}
	tr := SharedHTTPTransport()
	if tr.MaxIdleConns != 100 || tr.MaxIdleConnsPerHost != 20 {
		t.Fatalf("unexpected transport pool settings: %+v", tr)
	}
}
