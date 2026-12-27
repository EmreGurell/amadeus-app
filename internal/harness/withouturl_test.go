package harness

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// closedURL is a base URL nothing listens on, its path carrying mark.
func closedURL(t *testing.T, mark string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return "http://" + addr + "/" + mark + "/v1/chat/completions"
}

// A refused connection's text names what failed, not the URL; the failure
// still reads as the network error it is (transient, ECONNREFUSED).
func TestWithoutURLDropsTheURLAndKeepsTheCause(t *testing.T) {
	const mark = "yol-gizli-isaret-7731"
	req, err := http.NewRequest(http.MethodPost, closedURL(t, mark), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, doErr := http.DefaultClient.Do(req)
	if doErr == nil || !strings.Contains(doErr.Error(), mark) {
		t.Fatalf("the test needs a *url.Error naming the URL, got %v", doErr)
	}
	ctx := context.Background()
	err = TransportError(ctx, fmt.Errorf("test: sunucuya ulaşılamadı: %w", WithoutURL(doErr)))
	if strings.Contains(err.Error(), mark) || strings.Contains(err.Error(), "127.0.0.1:") && strings.Contains(err.Error(), "/v1") {
		t.Fatalf("error carries the URL: %v", err)
	}
	if !strings.Contains(err.Error(), "bağlantı reddedildi") {
		t.Fatalf("error lost its cause: %v", err)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) || !IsRetryable(err) {
		t.Fatalf("classification changed: %v retryable=%v", err, IsRetryable(err))
	}
}

// A client timeout stays a timeout (isNetTimeout), and a stop stays a stop.
func TestWithoutURLKeepsTimeoutAndCancel(t *testing.T) {
	const mark = "yol-gizli-isaret-9012"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close() // never answers
		}
	}()
	client := &http.Client{Timeout: 50 * time.Millisecond}
	_, doErr := client.Get("http://" + ln.Addr().String() + "/" + mark)
	got := WithoutURL(doErr)
	if strings.Contains(got.Error(), mark) || !isNetTimeout(got) {
		t.Fatalf("timeout: %v (timeout=%v)", got, isNetTimeout(got))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/"+mark, nil)
	_, doErr = http.DefaultClient.Do(req)
	got = WithoutURL(doErr)
	if strings.Contains(got.Error(), mark) || !errors.Is(got, context.Canceled) {
		t.Fatalf("cancel: %v", got)
	}
	// Anything that is not a *url.Error is left alone.
	plain := errors.New("başka")
	if WithoutURL(plain) != plain || WithoutURL(nil) != nil {
		t.Fatal("non-url errors changed")
	}
}

// E3. The text names the kind of failure only: not the host a DNS lookup
// could not find, not the address and port a dial was refused at. What the
// error is underneath (errors.As/Is, Timeout, whether it is retried) does
// not change.
func TestWithoutURLNamesNoServer(t *testing.T) {
	const host = "gizli-sunucu-4471.invalid"
	const port = "47113"
	wrap := func(inner error) error {
		return &url.Error{Op: "Post", URL: "http://" + host + ":" + port + "/v1/chat/completions", Err: inner}
	}
	dial := func(inner error) error {
		return &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 47113}, Err: inner}
	}
	dnsNotFound := func(err error) bool { var d *net.DNSError; return errors.As(err, &d) && d.IsNotFound }
	dnsTimeout := func(err error) bool { var d *net.DNSError; return errors.As(err, &d) && d.IsTimeout }
	certFailed := func(err error) bool { var c *tls.CertificateVerificationError; return errors.As(err, &c) }
	opFailed := func(err error) bool { var o *net.OpError; return errors.As(err, &o) }
	for name, tc := range map[string]struct {
		err       error
		text      string
		retryable bool
		is        func(error) bool
	}{
		"no such host": {
			wrap(dial(&net.DNSError{Err: "no such host", Name: host, Server: "10.9.8.7:53", IsNotFound: true})),
			"sunucu adı çözülemedi", false, dnsNotFound,
		},
		"resolver timeout": {
			wrap(dial(&net.DNSError{Err: "i/o timeout", Name: host, Server: "10.9.8.7:53", IsTimeout: true})),
			"zaman aşımı", true, dnsTimeout,
		},
		"resolver timeout, no dial error around it": {
			wrap(&net.DNSError{Err: "lookup timed out", Name: host, Server: "10.9.8.7:53", IsTimeout: true}),
			"zaman aşımı", true, dnsTimeout,
		},
		"refused": {
			wrap(dial(&os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED})),
			"bağlantı reddedildi", true, func(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) },
		},
		"reset": {
			wrap(dial(&os.SyscallError{Syscall: "read", Err: syscall.ECONNRESET})),
			"bağlantı kesildi", true, func(err error) bool { return errors.Is(err, syscall.ECONNRESET) },
		},
		"tls": {
			wrap(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}),
			"TLS hatası", false, certFailed,
		},
		"other": {
			wrap(dial(errors.New("dial " + host + ":" + port + ": something odd"))),
			"bağlantı kurulamadı", true, opFailed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(tc.err.Error(), host) {
				t.Fatalf("the test needs an error naming the host: %v", tc.err)
			}
			before := IsRetryable(TransportError(context.Background(), tc.err))
			got := TransportError(context.Background(), fmt.Errorf("test: sunucuya ulaşılamadı: %w", WithoutURL(tc.err)))
			for _, leak := range []string{host, "gizli-sunucu", port, "10.9.8.7"} {
				if strings.Contains(got.Error(), leak) {
					t.Fatalf("text carries %q: %v", leak, got)
				}
			}
			if got.Error() != "test: sunucuya ulaşılamadı: "+tc.text {
				t.Fatalf("text %q, want %q", got.Error(), tc.text)
			}
			if IsRetryable(got) != tc.retryable || IsRetryable(got) != before {
				t.Fatalf("retryable=%v, want %v (before WithoutURL %v)", IsRetryable(got), tc.retryable, before)
			}
			if !tc.is(got) {
				t.Fatalf("lost what the error is: %#v", got)
			}
		})
	}
}

// A real refused dial and a real failed lookup, through http.Client: the
// text names neither the port nor the host.
func TestWithoutURLRealFailuresNameNoServer(t *testing.T) {
	refused := closedURL(t, "yol")
	u, _ := url.Parse(refused)
	_, doErr := http.Post(refused, "application/json", nil)
	got := WithoutURL(doErr)
	if strings.Contains(got.Error(), u.Port()) || got.Error() != "bağlantı reddedildi" || !IsRetryable(TransportError(context.Background(), got)) {
		t.Fatalf("refused: %q", got)
	}

	const host = "gizli-sunucu-9203.invalid"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/v1/models", nil)
	_, doErr = http.DefaultClient.Do(req)
	if doErr == nil {
		t.Skip("the lookup did not fail here")
	}
	got = WithoutURL(doErr)
	if strings.Contains(got.Error(), "gizli-sunucu") {
		t.Fatalf("lookup: %q", got)
	}
	var dnsErr *net.DNSError
	if errors.As(doErr, &dnsErr) {
		want := "sunucu adı çözülemedi"
		if dnsErr.IsTimeout {
			want = "zaman aşımı"
		}
		if got.Error() != want || !errors.As(got, &dnsErr) {
			t.Fatalf("lookup: %q, want %q with its DNS error", got, want)
		}
	}
}

// A failed body read says its kind only, and is classified as before; what
// says nothing about the connection is left as it is.
func TestWithoutAddressKeepsTheClassification(t *testing.T) {
	read := func(inner error) error {
		return &net.OpError{Op: "read", Net: "tcp",
			Source: &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 51111},
			Addr:   &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 47113}, Err: inner}
	}
	for name, tc := range map[string]struct {
		err  error
		text string
	}{
		"reset":      {read(&os.SyscallError{Syscall: "read", Err: syscall.ECONNRESET}), "bağlantı kesildi"},
		"timeout":    {read(os.ErrDeadlineExceeded), "zaman aşımı"},
		"other":      {read(errors.New("something odd")), "bağlantı hatası"},
		"cut":        {io.ErrUnexpectedEOF, "bağlantı kesildi"},
		"canceled":   {context.Canceled, "context canceled"},
		"deadline":   {context.DeadlineExceeded, "zaman aşımı"},
		"too long":   {bufio.ErrTooLong, bufio.ErrTooLong.Error()},
		"not JSON":   {json.Unmarshal([]byte("<"), new(any)), "invalid character '<' looking for beginning of value"},
		"wrong type": {json.Unmarshal([]byte(`"a"`), new(int)), "json: cannot unmarshal string into Go value of type int"},
	} {
		t.Run(name, func(t *testing.T) {
			got := WithoutAddress(tc.err)
			if got.Error() != tc.text {
				t.Fatalf("text %q, want %q", got.Error(), tc.text)
			}
			if !errors.Is(got, tc.err) || isNetTimeout(got) != isNetTimeout(tc.err) {
				t.Fatalf("lost what the error is: %#v", got)
			}
			before := StreamError(context.Background(), tc.err).(*ProviderError)
			after := StreamError(context.Background(), fmt.Errorf("test: %w", got)).(*ProviderError)
			if before.Class != after.Class || before.Transient != after.Transient {
				t.Fatalf("classified %s/%v, was %s/%v", after.Class, after.Transient, before.Class, before.Transient)
			}
		})
	}
	if WithoutAddress(nil) != nil {
		t.Fatal("nil changed")
	}
}
