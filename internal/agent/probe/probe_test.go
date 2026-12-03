package probe

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dn-11/11dog/internal/model"
	"github.com/google/uuid"
	"github.com/miekg/dns"
	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
)

func TestDefaultTimeoutMsAndValidation(t *testing.T) {
	if got := defaultTimeoutMs(model.ProbeTraceroute); got != 40000 {
		t.Fatalf("defaultTimeoutMs(traceroute) = %d, want 40000", got)
	}
	for _, pt := range []model.ProbeType{model.ProbePing, model.ProbeTcping, model.ProbeHTTP, model.ProbeDNS} {
		if got := defaultTimeoutMs(pt); got != 15000 {
			t.Fatalf("defaultTimeoutMs(%s) = %d, want 15000", pt, got)
		}
	}

	res := Run(context.Background(), "t1", "s1", uuid.New(), model.ProbeType("bogus"), "127.0.0.1", 0, model.ProbeParams{}, nil)
	if res.Status != model.StatusError || !strings.Contains(res.ErrorMessage, "unsupported probe type") {
		t.Fatalf("unexpected unsupported probe result: %+v", res)
	}

	for _, pt := range []model.ProbeType{model.ProbePing, model.ProbeTcping, model.ProbeTraceroute} {
		params := model.ProbeParams{}
		if pt == model.ProbeTcping {
			params.Tcping = &model.TcpingParams{Port: 80}
		}
		v6Res := Run(context.Background(), "t2", "s2", uuid.New(), pt, "fd00::1", 1000, params, nil)
		if v6Res.Status != model.StatusError {
			t.Fatalf("expected StatusError for IPv6 %s, got %+v", pt, v6Res)
		}
	}

	if got := extractHost("https://example.dn11:8443/path"); got != "example.dn11" {
		t.Fatalf("extractHost(URL) = %q, want example.dn11", got)
	}
	if got := extractHost("172.16.0.1:80"); got != "172.16.0.1" {
		t.Fatalf("extractHost(host:port) = %q, want 172.16.0.1", got)
	}
}

func TestRunTcpingSingleCheck(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp4: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	port := uint32(ln.Addr().(*net.TCPAddr).Port)
	res := Run(context.Background(), "t1", "s1", uuid.New(), model.ProbeTcping, "127.0.0.1", 0, model.ProbeParams{
		Tcping: &model.TcpingParams{Port: port},
	}, nil)
	if res.Status != model.StatusCompleted || res.Tcping == nil {
		t.Fatalf("unexpected tcping result: %+v", res)
	}
	if res.Tcping.Sent != 1 || res.Tcping.Connected != 1 || res.Tcping.LossPercent != 0 || res.Tcping.State != "open" || len(res.Tcping.RTTsMs) != 1 {
		t.Fatalf("expected single open tcping check, got %+v", res.Tcping)
	}

	for _, badPort := range []uint32{0, 65536} {
		badRes := Run(context.Background(), "t2", "s2", uuid.New(), model.ProbeTcping, "127.0.0.1", 1000, model.ProbeParams{
			Tcping: &model.TcpingParams{Port: badPort},
		}, nil)
		if badRes.Status != model.StatusError {
			t.Fatalf("port %d expected StatusError, got %+v", badPort, badRes)
		}
	}

	closedLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := uint32(closedLn.Addr().(*net.TCPAddr).Port)
	_ = closedLn.Close()

	closedRes := Run(context.Background(), "t3", "s3", uuid.New(), model.ProbeTcping, "127.0.0.1", 2000, model.ProbeParams{
		Tcping: &model.TcpingParams{Port: closedPort},
	}, nil)
	if closedRes.Tcping == nil || closedRes.Tcping.Sent != 1 || closedRes.Tcping.Connected != 0 || closedRes.Tcping.LossPercent != 100 {
		t.Fatalf("expected single failed tcping check, got %+v", closedRes)
	}

	// Timeout case (192.0.2.1 TEST-NET-1 with short 25ms deadline)
	toRes := Run(context.Background(), "t4", "s4", uuid.New(), model.ProbeTcping, "192.0.2.1", 25, model.ProbeParams{
		Tcping: &model.TcpingParams{Port: 80},
	}, nil)
	if toRes.Status != model.StatusTimeout || toRes.Tcping == nil || toRes.Tcping.State != "timeout" || toRes.Tcping.Sent != 1 {
		t.Fatalf("expected StatusTimeout for unreachable TEST-NET-1, got %+v", toRes)
	}

	// Cancelled context case
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelRes := Run(cancelCtx, "t5", "s5", uuid.New(), model.ProbeTcping, "127.0.0.1", 2000, model.ProbeParams{
		Tcping: &model.TcpingParams{Port: port},
	}, nil)
	if cancelRes.Status != model.StatusCancelled {
		t.Fatalf("expected StatusCancelled for cancelled tcping context, got %+v", cancelRes)
	}
}

func TestRunHTTPNoRedirect302(t *testing.T) {
	var hitFinal atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			hitFinal.Store(true)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("final"))
			return
		}
		http.Redirect(w, r, "/final", http.StatusFound)
	}))
	defer srv.Close()

	res := Run(context.Background(), "t1", "s1", uuid.New(), model.ProbeHTTP, srv.URL+"/redir", 0, model.ProbeParams{}, nil)
	if res.Status != model.StatusCompleted || res.HTTP == nil {
		t.Fatalf("unexpected HTTP result: %+v", res)
	}
	if res.HTTP.StatusCode != http.StatusFound {
		t.Fatalf("StatusCode = %d, want 302", res.HTTP.StatusCode)
	}
	if res.HTTP.RedirectCount != 0 {
		t.Fatalf("RedirectCount = %d, want 0", res.HTTP.RedirectCount)
	}
	if res.HTTP.FinalURL != srv.URL+"/redir" {
		t.Fatalf("FinalURL = %q, want %q", res.HTTP.FinalURL, srv.URL+"/redir")
	}
	if hitFinal.Load() {
		t.Fatal("redirect target /final was unexpectedly requested")
	}
	if res.HTTP.Timing == nil {
		t.Fatal("expected Timing to be populated")
	}
}

func TestRunHTTPUntrustedTLSCertFails(t *testing.T) {
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer tlsSrv.Close()

	res := Run(context.Background(), "t1", "s1", uuid.New(), model.ProbeHTTP, tlsSrv.URL, 5000, model.ProbeParams{}, nil)
	if res.Status != model.StatusError || res.HTTP != nil || res.ErrorMessage == "" {
		t.Fatalf("expected TLS verification failure StatusError, got %+v", res)
	}
}

func TestRunHTTPMethodsAndTimeout(t *testing.T) {
	var gotMethod atomic.Value
	var gotUA atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			time.Sleep(300 * time.Millisecond)
		}
		gotMethod.Store(r.Method)
		gotUA.Store(r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()

	headRes := Run(context.Background(), "t1", "s1", uuid.New(), model.ProbeHTTP, srv.URL, 0, model.ProbeParams{
		HTTP: &model.HTTPParams{Method: "head"},
	}, nil)
	if headRes.Status != model.StatusCompleted || headRes.HTTP == nil || headRes.HTTP.StatusCode != 200 {
		t.Fatalf("HEAD failed: %+v", headRes)
	}
	if gotMethod.Load() != http.MethodHead {
		t.Fatalf("server saw method %v, want HEAD", gotMethod.Load())
	}
	if ua, _ := gotUA.Load().(string); !strings.Contains(ua, "11Dog-Agent") {
		t.Fatalf("unexpected User-Agent %q", ua)
	}

	badMethod := Run(context.Background(), "t2", "s2", uuid.New(), model.ProbeHTTP, srv.URL, 0, model.ProbeParams{
		HTTP: &model.HTTPParams{Method: "POST"},
	}, nil)
	if badMethod.Status != model.StatusError {
		t.Fatalf("expected StatusError for POST method, got %+v", badMethod)
	}

	slowRes := Run(context.Background(), "t3", "s3", uuid.New(), model.ProbeHTTP, srv.URL+"/slow", 50, model.ProbeParams{}, nil)
	if slowRes.Status != model.StatusTimeout {
		t.Fatalf("expected StatusTimeout on slow HTTP response, got %+v", slowRes)
	}
}

func TestRunHTTPExtraPaths(t *testing.T) {
	// 1. Uppercase HTTP:// normalization & ftp:// rejection
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("A"), (1<<20)+4096))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	upperHTTP := strings.Replace(srv.URL, "http://", "HTTP://", 1) + "/ok"
	resUpper := Run(context.Background(), "t-up", "s-up", uuid.New(), model.ProbeHTTP, upperHTTP, 3000, model.ProbeParams{}, nil)
	if resUpper.Status != model.StatusCompleted || resUpper.HTTP == nil || resUpper.HTTP.StatusCode != 200 || !strings.HasPrefix(resUpper.HTTP.FinalURL, "http://") {
		t.Fatalf("expected uppercase HTTP:// to succeed and normalize, got %+v", resUpper)
	}

	resFTP := Run(context.Background(), "t-ftp", "s-ftp", uuid.New(), model.ProbeHTTP, "ftp://127.0.0.1/ok", 3000, model.ProbeParams{}, nil)
	if resFTP.Status != model.StatusError || resFTP.HTTP != nil {
		t.Fatalf("expected ftp:// scheme to fail with StatusError, got %+v", resFTP)
	}

	// 2. 1 MiB body cap
	resBig := Run(context.Background(), "t-big", "s-big", uuid.New(), model.ProbeHTTP, srv.URL+"/big", 3000, model.ProbeParams{}, nil)
	if resBig.Status != model.StatusCompleted || resBig.HTTP == nil || resBig.HTTP.ContentLength != 1<<20 {
		t.Fatalf("expected 1 MiB body cap (1048576), got %+v", resBig)
	}

	// 3. Trusted HTTPS TLSVersion / TLSSubject + uppercase HTTPS://
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "probe-tls.dn11"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	tlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("tls-ok"))
	}))
	tlsSrv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}},
	}
	tlsSrv.StartTLS()
	defer tlsSrv.Close()

	pool := x509.NewCertPool()
	pool.AddCert(cert)
	origRoot := testRootCAs
	testRootCAs = pool
	t.Cleanup(func() { testRootCAs = origRoot })

	upperHTTPS := strings.Replace(tlsSrv.URL, "https://", "HTTPS://", 1)
	resTLS := Run(context.Background(), "t-tls", "s-tls", uuid.New(), model.ProbeHTTP, upperHTTPS, 3000, model.ProbeParams{}, nil)
	if resTLS.Status != model.StatusCompleted || resTLS.HTTP == nil {
		t.Fatalf("trusted HTTPS probe failed: %+v", resTLS)
	}
	if !strings.HasPrefix(resTLS.HTTP.TLSVersion, "TLS ") || resTLS.HTTP.TLSSubject != "probe-tls.dn11" {
		t.Fatalf("expected TLSVersion & TLSSubject=probe-tls.dn11, got %+v", resTLS.HTTP)
	}

	// 4. Context cancel during body read -> StatusCancelled
	firstChunkSent := make(chan struct{})
	cancelBodySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(firstChunkSent)
		<-r.Context().Done()
	}))
	defer cancelBodySrv.Close()

	cancelCtx, cancelFn := context.WithCancel(context.Background())
	go func() {
		<-firstChunkSent
		time.Sleep(20 * time.Millisecond)
		cancelFn()
	}()
	resCancel := Run(cancelCtx, "t-cancel", "s-cancel", uuid.New(), model.ProbeHTTP, cancelBodySrv.URL, 5000, model.ProbeParams{}, nil)
	if resCancel.Status != model.StatusCancelled {
		t.Fatalf("expected StatusCancelled on body-read context cancel, got %+v", resCancel)
	}
}

type fakePingConn struct {
	mu       sync.Mutex
	written  [][]byte
	timeout  bool
	replyTTL int
	peerIP   string
}

func (f *fakePingConn) WriteTo(b []byte, _ net.Addr) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := append([]byte(nil), b...)
	f.written = append(f.written, cp)
	return len(b), nil
}

func (f *fakePingConn) SetReadDeadline(_ time.Time) error { return nil }

func (f *fakePingConn) ReadPacket(buf []byte) (int, int, net.Addr, error) {
	if f.timeout {
		return 0, 0, nil, os.ErrDeadlineExceeded
	}
	f.mu.Lock()
	last := f.written[len(f.written)-1]
	f.mu.Unlock()

	parsed, err := icmp.ParseMessage(1, last)
	if err != nil {
		return 0, 0, nil, err
	}
	echo := parsed.Body.(*icmp.Echo)
	if len(echo.Data) != 56 {
		return 0, 0, nil, errors.New("unexpected ping payload length")
	}
	reply := icmp.Message{
		Type: ipv4.ICMPTypeEchoReply,
		Code: 0,
		Body: &icmp.Echo{
			ID:   echo.ID,
			Seq:  echo.Seq,
			Data: echo.Data,
		},
	}
	wire, err := reply.Marshal(nil)
	if err != nil {
		return 0, 0, nil, err
	}
	n := copy(buf, wire)
	return n, f.replyTTL, &net.IPAddr{IP: net.ParseIP(f.peerIP)}, nil
}

func (f *fakePingConn) Close() error { return nil }

func TestRunPingSingleCheckMocked(t *testing.T) {
	origOpen := openICMPConnFn
	t.Cleanup(func() { openICMPConnFn = origOpen })

	fake := &fakePingConn{replyTTL: 64, peerIP: "127.0.0.1"}
	openICMPConnFn = func() (icmpPacketConn, bool, error) {
		return fake, false, nil
	}

	var progressCount int
	res := Run(context.Background(), "t1", "s1", uuid.New(), model.ProbePing, "127.0.0.1", 0, model.ProbeParams{}, func(p *model.ProgressPayload) {
		if p != nil && p.PingPacket != nil {
			progressCount++
		}
	})
	if res.Status != model.StatusCompleted || res.Ping == nil {
		t.Fatalf("unexpected ping result: %+v", res)
	}
	if res.Ping.Sent != 1 || res.Ping.Received != 1 || res.Ping.LossPercent != 0 || len(res.Ping.Packets) != 1 {
		t.Fatalf("expected 1 ping packet sent & received, got %+v", res.Ping)
	}
	if res.Ping.TTL != 64 || res.Ping.MdevRTTMs != 0 || progressCount != 1 {
		t.Fatalf("unexpected ping stats/progress: %+v progress=%d", res.Ping, progressCount)
	}
	if len(fake.written) != 1 {
		t.Fatalf("expected 1 WriteTo call, got %d", len(fake.written))
	}

	// Timeout case
	fakeTimeout := &fakePingConn{timeout: true, peerIP: "127.0.0.1"}
	openICMPConnFn = func() (icmpPacketConn, bool, error) {
		return fakeTimeout, false, nil
	}
	toRes := Run(context.Background(), "t2", "s2", uuid.New(), model.ProbePing, "127.0.0.1", 1000, model.ProbeParams{}, nil)
	if toRes.Status != model.StatusTimeout || toRes.Ping == nil || toRes.Ping.Sent != 1 || toRes.Ping.Received != 0 || toRes.Ping.LossPercent != 100 || !toRes.Ping.Packets[0].Timeout {
		t.Fatalf("expected single ping timeout, got %+v", toRes)
	}

	// Helper coverage
	minV, avgV, maxV, mdevV := calcRTTStats([]float64{10.0, 20.0})
	if minV != 10 || avgV != 15 || maxV != 20 || mdevV != 5 {
		t.Fatalf("calcRTTStats = (%v,%v,%v,%v), want (10,15,20,5)", minV, avgV, maxV, mdevV)
	}
	if got := peerIPString(&net.UDPAddr{IP: net.ParseIP("172.16.0.1"), Port: 1234}); got != "172.16.0.1" {
		t.Fatalf("peerIPString = %q, want 172.16.0.1", got)
	}
}

type fakePingExtraConn struct {
	mu           sync.Mutex
	writeErr     error
	written      [][]byte
	replySteps   int
	unprivileged bool
}

func (f *fakePingExtraConn) WriteTo(b []byte, _ net.Addr) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.written = append(f.written, append([]byte(nil), b...))
	return len(b), nil
}

func (f *fakePingExtraConn) SetReadDeadline(_ time.Time) error { return nil }

func (f *fakePingExtraConn) ReadPacket(buf []byte) (int, int, net.Addr, error) {
	f.mu.Lock()
	last := f.written[len(f.written)-1]
	step := f.replySteps
	f.replySteps++
	f.mu.Unlock()

	parsed, err := icmp.ParseMessage(1, last)
	if err != nil {
		return 0, 0, nil, err
	}
	echo := parsed.Body.(*icmp.Echo)

	var id, seq int
	peer := "127.0.0.1"
	switch step {
	case 0:
		// Mismatched ID (when privileged)
		id = echo.ID ^ 0x00ff
		seq = echo.Seq
	case 1:
		// Mismatched Seq
		id = echo.ID
		seq = echo.Seq + 99
	case 2:
		// Mismatched peer IP
		id = echo.ID
		seq = echo.Seq
		peer = "10.0.0.99"
	default:
		// Matching reply
		id = echo.ID
		seq = echo.Seq
	}

	reply := icmp.Message{
		Type: ipv4.ICMPTypeEchoReply,
		Code: 0,
		Body: &icmp.Echo{ID: id, Seq: seq, Data: echo.Data},
	}
	wire, err := reply.Marshal(nil)
	if err != nil {
		return 0, 0, nil, err
	}
	n := copy(buf, wire)
	return n, 64, &net.IPAddr{IP: net.ParseIP(peer)}, nil
}

func (f *fakePingExtraConn) Close() error { return nil }

func TestRunPingExtraPaths(t *testing.T) {
	origOpen := openICMPConnFn
	t.Cleanup(func() { openICMPConnFn = origOpen })

	// 1. Mismatched ID / Seq / peerIP filtered before accepting valid reply
	fakeFilter := &fakePingExtraConn{}
	openICMPConnFn = func() (icmpPacketConn, bool, error) {
		return fakeFilter, false, nil
	}
	resFilter := Run(context.Background(), "tp-filt", "sp-filt", uuid.New(), model.ProbePing, "127.0.0.1", 0, model.ProbeParams{}, nil)
	if resFilter.Status != model.StatusCompleted || resFilter.Ping == nil || resFilter.Ping.Received != 1 || resFilter.Ping.Packets[0].ReplyIP != "127.0.0.1" {
		t.Fatalf("expected filtered ping to accept matching reply, got %+v", resFilter)
	}
	if fakeFilter.replySteps < 4 {
		t.Fatalf("expected >=4 ReadPacket iterations filtering bogus replies, got %d", fakeFilter.replySteps)
	}

	// 2. unprivileged=true accepts reply even if echo ID differs
	fakeUnpriv := &fakePingExtraConn{replySteps: 0, unprivileged: true}
	openICMPConnFn = func() (icmpPacketConn, bool, error) {
		return fakeUnpriv, true, nil
	}
	resUnpriv := Run(context.Background(), "tp-unpriv", "sp-unpriv", uuid.New(), model.ProbePing, "127.0.0.1", 0, model.ProbeParams{}, nil)
	if resUnpriv.Status != model.StatusCompleted || resUnpriv.Ping == nil || resUnpriv.Ping.Received != 1 {
		t.Fatalf("expected unprivileged ping to succeed, got %+v", resUnpriv)
	}

	// 3. WriteTo failure marks packet timeout & StatusTimeout
	fakeWriteErr := &fakePingExtraConn{writeErr: errors.New("send failed")}
	openICMPConnFn = func() (icmpPacketConn, bool, error) {
		return fakeWriteErr, false, nil
	}
	resWriteErr := Run(context.Background(), "tp-werr", "sp-werr", uuid.New(), model.ProbePing, "127.0.0.1", 0, model.ProbeParams{}, nil)
	if resWriteErr.Status != model.StatusTimeout || resWriteErr.Ping == nil || resWriteErr.Ping.Sent != 1 || resWriteErr.Ping.Received != 0 || !resWriteErr.Ping.Packets[0].Timeout {
		t.Fatalf("expected WriteTo error to yield StatusTimeout with timeout packet, got %+v", resWriteErr)
	}

	// 4. Context cancelled with no reply -> StatusCancelled
	fakeTimeout := &fakePingConn{timeout: true, peerIP: "127.0.0.1"}
	openICMPConnFn = func() (icmpPacketConn, bool, error) {
		return fakeTimeout, false, nil
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	// Cancel immediately before loop breaks, or pass already-cancelled? Note if ctx cancelled before loop, Sent=0;
	// Wait: cancel after WriteTo by cancelling inside WriteTo or cancelling before ReadPacket finishes!
	_ = cancelCtx
	fakeCancelConn := &fakePingCancelConn{onWrite: cancel}
	openICMPConnFn = func() (icmpPacketConn, bool, error) {
		return fakeCancelConn, false, nil
	}
	resCancel := Run(cancelCtx, "tp-can", "sp-can", uuid.New(), model.ProbePing, "127.0.0.1", 1000, model.ProbeParams{}, nil)
	if resCancel.Status != model.StatusCancelled {
		t.Fatalf("expected StatusCancelled when ctx cancelled during ping, got %+v", resCancel)
	}
}

type fakePingCancelConn struct {
	onWrite func()
}

func (f *fakePingCancelConn) WriteTo(b []byte, _ net.Addr) (int, error) {
	if f.onWrite != nil {
		f.onWrite()
	}
	return len(b), nil
}
func (f *fakePingCancelConn) SetReadDeadline(_ time.Time) error { return nil }
func (f *fakePingCancelConn) ReadPacket(_ []byte) (int, int, net.Addr, error) {
	return 0, 0, nil, os.ErrDeadlineExceeded
}
func (f *fakePingCancelConn) Close() error { return nil }

type fakeRawTracerouteConn struct {
	mu          sync.Mutex
	curTTL      int
	written     [][]byte
	timeoutAll  bool
	maxTTLSeen  int
	queriesAt1  int
}

func (f *fakeRawTracerouteConn) SetTTL(ttl int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.curTTL = ttl
	if ttl > f.maxTTLSeen {
		f.maxTTLSeen = ttl
	}
	return nil
}

func (f *fakeRawTracerouteConn) WriteTo(b []byte, _ net.Addr) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.curTTL == 1 {
		f.queriesAt1++
	}
	f.written = append(f.written, append([]byte(nil), b...))
	return len(b), nil
}

func (f *fakeRawTracerouteConn) SetReadDeadline(_ time.Time) error { return nil }

func (f *fakeRawTracerouteConn) ReadFrom(buf []byte) (int, net.Addr, error) {
	if f.timeoutAll {
		return 0, nil, os.ErrDeadlineExceeded
	}
	f.mu.Lock()
	ttl := f.curTTL
	last := f.written[len(f.written)-1]
	f.mu.Unlock()

	parsed, err := icmp.ParseMessage(1, last)
	if err != nil {
		return 0, nil, err
	}
	echo := parsed.Body.(*icmp.Echo)

	if ttl == 1 {
		// Embed minimal 20-byte IPv4 header + 8-byte ICMP Echo header
		embedded := make([]byte, 28)
		embedded[0] = 0x45
		embedded[8] = 1
		embedded[9] = 1
		copy(embedded[20:], last[:8])
		msg := icmp.Message{
			Type: ipv4.ICMPTypeTimeExceeded,
			Code: 0,
			Body: &icmp.TimeExceeded{Data: embedded},
		}
		wire, err := msg.Marshal(nil)
		if err != nil {
			return 0, nil, err
		}
		n := copy(buf, wire)
		return n, &net.IPAddr{IP: net.ParseIP("172.16.0.10")}, nil
	}

	msg := icmp.Message{
		Type: ipv4.ICMPTypeEchoReply,
		Code: 0,
		Body: &icmp.Echo{ID: echo.ID, Seq: echo.Seq, Data: echo.Data},
	}
	wire, err := msg.Marshal(nil)
	if err != nil {
		return 0, nil, err
	}
	n := copy(buf, wire)
	return n, &net.IPAddr{IP: net.ParseIP("172.16.0.1")}, nil
}

func (f *fakeRawTracerouteConn) Close() error { return nil }

func TestRunTracerouteMockedAndHelpers(t *testing.T) {
	// extractEmbeddedEchoIDSeq valid and malformed
	valid := make([]byte, 28)
	valid[0] = 0x45
	binary.BigEndian.PutUint16(valid[24:26], 0x1234)
	binary.BigEndian.PutUint16(valid[26:28], 7)
	id, seq, ok := extractEmbeddedEchoIDSeq(valid)
	if !ok || id != 0x1234 || seq != 7 {
		t.Fatalf("extractEmbeddedEchoIDSeq = (%x, %d, %v), want (0x1234, 7, true)", id, seq, ok)
	}
	if _, _, ok := extractEmbeddedEchoIDSeq([]byte{0x45, 0x00}); ok {
		t.Fatal("expected short packet to return ok=false")
	}

	origOpen := openRawICMPFn
	t.Cleanup(func() { openRawICMPFn = origOpen })

	fake := &fakeRawTracerouteConn{}
	openRawICMPFn = func() (rawICMPConn, error) { return fake, nil }

	var progressHops int
	res := Run(context.Background(), "t1", "s1", uuid.New(), model.ProbeTraceroute, "172.16.0.1", 0, model.ProbeParams{}, func(p *model.ProgressPayload) {
		if p != nil && p.TracerouteHop != nil {
			progressHops++
		}
	})
	if res.Status != model.StatusCompleted || res.Traceroute == nil {
		t.Fatalf("unexpected traceroute result: %+v", res)
	}
	if !res.Traceroute.Reached || len(res.Traceroute.Hops) != 2 || progressHops != 2 {
		t.Fatalf("unexpected traceroute hops=%+v progress=%d", res.Traceroute, progressHops)
	}
	if fake.queriesAt1 != 3 {
		t.Fatalf("expected hardcoded queriesPerHop=3, got %d", fake.queriesAt1)
	}

	// Verify maxHops = 30
	fakeMax := &fakeRawTracerouteConn{timeoutAll: true}
	openRawICMPFn = func() (rawICMPConn, error) { return fakeMax, nil }
	maxRes := Run(context.Background(), "t2", "s2", uuid.New(), model.ProbeTraceroute, "172.16.0.1", 0, model.ProbeParams{}, nil)
	if maxRes.Traceroute == nil || len(maxRes.Traceroute.Hops) != 30 || fakeMax.maxTTLSeen != 30 || maxRes.Traceroute.Reached {
		t.Fatalf("expected hardcoded maxHops=30, got hops=%d maxTTL=%d", len(maxRes.Traceroute.Hops), fakeMax.maxTTLSeen)
	}

	// Raw socket error
	openRawICMPFn = func() (rawICMPConn, error) { return nil, errors.New("operation not permitted") }
	errRes := Run(context.Background(), "t3", "s3", uuid.New(), model.ProbeTraceroute, "172.16.0.1", 1000, model.ProbeParams{}, nil)
	if errRes.Status != model.StatusError {
		t.Fatalf("expected StatusError on raw socket failure, got %+v", errRes)
	}
}

type fakeTracerouteExtraConn struct {
	setTTLErr error
	ihlByte   byte
	curTTL    int
	written   [][]byte
}

func (f *fakeTracerouteExtraConn) SetTTL(ttl int) error {
	if f.setTTLErr != nil {
		return f.setTTLErr
	}
	f.curTTL = ttl
	return nil
}

func (f *fakeTracerouteExtraConn) WriteTo(b []byte, _ net.Addr) (int, error) {
	f.written = append(f.written, append([]byte(nil), b...))
	return len(b), nil
}

func (f *fakeTracerouteExtraConn) SetReadDeadline(_ time.Time) error { return nil }

func (f *fakeTracerouteExtraConn) ReadFrom(buf []byte) (int, net.Addr, error) {
	last := f.written[len(f.written)-1]
	parsed, err := icmp.ParseMessage(1, last)
	if err != nil {
		return 0, nil, err
	}
	echo := parsed.Body.(*icmp.Echo)
	if f.curTTL == 1 && f.ihlByte == 0x46 {
		embedded := make([]byte, 24+8)
		embedded[0] = 0x46 // 24-byte IPv4 header with options
		copy(embedded[24:], last[:8])
		msg := icmp.Message{
			Type: ipv4.ICMPTypeTimeExceeded,
			Code: 0,
			Body: &icmp.TimeExceeded{Data: embedded},
		}
		wire, err := msg.Marshal(nil)
		if err != nil {
			return 0, nil, err
		}
		n := copy(buf, wire)
		return n, &net.IPAddr{IP: net.ParseIP("172.16.0.10")}, nil
	}
	msg := icmp.Message{
		Type: ipv4.ICMPTypeEchoReply,
		Code: 0,
		Body: &icmp.Echo{ID: echo.ID, Seq: echo.Seq, Data: echo.Data},
	}
	wire, err := msg.Marshal(nil)
	if err != nil {
		return 0, nil, err
	}
	n := copy(buf, wire)
	return n, &net.IPAddr{IP: net.ParseIP("172.16.0.1")}, nil
}

func (f *fakeTracerouteExtraConn) Close() error { return nil }

func TestRunTracerouteExtraPaths(t *testing.T) {
	// 1. IPv4 options (IHL=6 -> 24 bytes) in extractEmbeddedEchoIDSeq & mocked TimeExceeded
	optHdr := make([]byte, 32)
	optHdr[0] = 0x46
	binary.BigEndian.PutUint16(optHdr[28:30], 0xabcd)
	binary.BigEndian.PutUint16(optHdr[30:32], 19)
	id, seq, ok := extractEmbeddedEchoIDSeq(optHdr)
	if !ok || id != 0xabcd || seq != 19 {
		t.Fatalf("extractEmbeddedEchoIDSeq(0x46) = (%x, %d, %v), want (0xabcd, 19, true)", id, seq, ok)
	}

	origOpen := openRawICMPFn
	t.Cleanup(func() { openRawICMPFn = origOpen })

	fakeOpt := &fakeTracerouteExtraConn{ihlByte: 0x46}
	openRawICMPFn = func() (rawICMPConn, error) { return fakeOpt, nil }
	resOpt := Run(context.Background(), "tr-opt", "sr-opt", uuid.New(), model.ProbeTraceroute, "172.16.0.1", 0, model.ProbeParams{}, nil)
	if resOpt.Status != model.StatusCompleted || resOpt.Traceroute == nil || len(resOpt.Traceroute.Hops) != 2 || resOpt.Traceroute.Hops[0].IP != "172.16.0.10" {
		t.Fatalf("expected traceroute with IPv4 options hop 1=172.16.0.10, got %+v", resOpt)
	}

	// 2. SetTTL error -> StatusError
	fakeTTLErr := &fakeTracerouteExtraConn{setTTLErr: errors.New("set ttl failed")}
	openRawICMPFn = func() (rawICMPConn, error) { return fakeTTLErr, nil }
	resTTLErr := Run(context.Background(), "tr-ttl", "sr-ttl", uuid.New(), model.ProbeTraceroute, "172.16.0.1", 1000, model.ProbeParams{}, nil)
	if resTTLErr.Status != model.StatusError {
		t.Fatalf("expected StatusError on SetTTL error, got %+v", resTTLErr)
	}

	// 3. Cancelled context -> StatusCancelled
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	openRawICMPFn = func() (rawICMPConn, error) { return &fakeRawTracerouteConn{}, nil }
	resCancel := Run(cancelCtx, "tr-can", "sr-can", uuid.New(), model.ProbeTraceroute, "172.16.0.1", 1000, model.ProbeParams{}, nil)
	if resCancel.Status != model.StatusCancelled {
		t.Fatalf("expected StatusCancelled on cancelled traceroute ctx, got %+v", resCancel)
	}
}

func TestRunDNSFixedServerAndLocalServer(t *testing.T) {
	if defaultDNSServerIP != "172.16.255.53" {
		t.Fatalf("defaultDNSServerIP = %q, want 172.16.255.53", defaultDNSServerIP)
	}
	if got, err := resolveDNSServer(""); err != nil || got != "172.16.255.53:53" {
		t.Fatalf("resolveDNSServer(\"\") = (%q, %v), want (\"172.16.255.53:53\", nil)", got, err)
	}
	if got, err := resolveDNSServer("8.8.8.8"); err != nil || got != "8.8.8.8:53" {
		t.Fatalf("resolveDNSServer(\"8.8.8.8\") = (%q, %v), want (\"8.8.8.8:53\", nil)", got, err)
	}

	// Default DNS server is used when DNSServer is omitted/empty.
	defaultRes := Run(context.Background(), "t-dns-default", "s-dns-default", uuid.New(), model.ProbeDNS, "example.dn11", 30, model.ProbeParams{
		DNS: &model.DNSParams{RecordType: "A"},
	}, nil)
	if defaultRes.DNS == nil || defaultRes.DNS.ServerUsed != "172.16.255.53:53" {
		t.Fatalf("expected default DNS server 172.16.255.53:53, got %+v", defaultRes)
	}

	// Invalid DNSServer inputs must be rejected strictly with StatusError.
	invalidDNSServers := []string{
		"dns.google",
		"127.0.0.1:53",
		"::1",
		"::ffff:127.0.0.1",
		"127.0.0.1/32",
		"   ",
		" 127.0.0.1",
		"127.0.0.1 ",
		"127.0.0.1 8.8.8.8",
		"0172.016.255.053",
		"[127.0.0.1]",
		"127.0.0.1%eth0",
	}
	for _, badSrv := range invalidDNSServers {
		if _, err := resolveDNSServer(badSrv); err == nil {
			t.Fatalf("resolveDNSServer(%q) expected error, got nil", badSrv)
		}
		badRes := Run(context.Background(), "t-dns-bad", "s-dns-bad", uuid.New(), model.ProbeDNS, "example.dn11", 1000, model.ProbeParams{
			DNS: &model.DNSParams{RecordType: "A", DNSServer: badSrv},
		}, nil)
		if badRes.Status != model.StatusError || badRes.ErrorMessage == "" {
			t.Fatalf("Run DNSServer=%q expected StatusError, got %+v", badSrv, badRes)
		}
	}

	for _, badRT := range []string{"AAAA", "ANY", "BOGUS"} {
		_, status, err := runDNSWithServer(context.Background(), "example.dn11", model.DNSParams{RecordType: badRT}, "127.0.0.1:53")
		if status != model.StatusError || err == nil {
			t.Fatalf("record_type %q expected StatusError, got status=%s err=%v", badRT, status, err)
		}
	}

	var tcpCalls atomic.Int32
	mux := dns.NewServeMux()
	mux.HandleFunc(".", func(w dns.ResponseWriter, r *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetReply(r)
		q := r.Question[0]
		if q.Name == "trunc.dn11." && w.LocalAddr().Network() == "udp" {
			resp.Truncated = true
			_ = w.WriteMsg(resp)
			return
		}
		if w.LocalAddr().Network() == "tcp" {
			tcpCalls.Add(1)
		}
		if q.Name == "slow.dn11." {
			time.Sleep(200 * time.Millisecond)
		}
		if q.Name == "nxdomain.dn11." {
			resp.Rcode = dns.RcodeNameError
			_ = w.WriteMsg(resp)
			return
		}
		switch q.Qtype {
		case dns.TypeA:
			resp.Answer = append(resp.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.ParseIP("172.16.10.1"),
			})
		case dns.TypeCNAME:
			resp.Answer = append(resp.Answer, &dns.CNAME{
				Hdr:    dns.RR_Header{Name: q.Name, Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 60},
				Target: "target.dn11.",
			})
		case dns.TypeMX:
			resp.Answer = append(resp.Answer, &dns.MX{
				Hdr:        dns.RR_Header{Name: q.Name, Rrtype: dns.TypeMX, Class: dns.ClassINET, Ttl: 60},
				Preference: 10,
				Mx:         "mail.dn11.",
			})
		case dns.TypeTXT:
			resp.Answer = append(resp.Answer, &dns.TXT{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 60},
				Txt: []string{"v=spf1", "-all"},
			})
		case dns.TypeNS:
			resp.Answer = append(resp.Answer, &dns.NS{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: 60},
				Ns:  "ns1.dn11.",
			})
		case dns.TypeSOA:
			resp.Answer = append(resp.Answer, &dns.SOA{
				Hdr:     dns.RR_Header{Name: q.Name, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 60},
				Ns:      "ns1.dn11.",
				Mbox:    "hostmaster.dn11.",
				Serial:  2026120301,
				Refresh: 3600,
				Retry:   600,
				Expire:  86400,
				Minttl:  300,
			})
		case dns.TypePTR:
			resp.Answer = append(resp.Answer, &dns.PTR{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 60},
				Ptr: "router.dn11.",
			})
		}
		_ = w.WriteMsg(resp)
	})

	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := pc.LocalAddr().String()
	tcpLn, err := net.Listen("tcp4", addr)
	if err != nil {
		_ = pc.Close()
		t.Fatal(err)
	}

	udpSrv := &dns.Server{PacketConn: pc, Handler: mux}
	tcpSrv := &dns.Server{Listener: tcpLn, Handler: mux}
	go func() { _ = udpSrv.ActivateAndServe() }()
	go func() { _ = tcpSrv.ActivateAndServe() }()
	t.Cleanup(func() {
		_ = udpSrv.Shutdown()
		_ = tcpSrv.Shutdown()
	})
	time.Sleep(30 * time.Millisecond)

	aRes, aStatus, aErr := runDNSWithServer(context.Background(), "example.dn11", model.DNSParams{RecordType: ""}, addr)
	if aErr != nil || aStatus != model.StatusCompleted || len(aRes.Records) != 1 || aRes.Records[0].Value != "172.16.10.1" {
		t.Fatalf("unexpected A query result: res=%+v status=%s err=%v", aRes, aStatus, aErr)
	}

	ptrRes, ptrStatus, ptrErr := runDNSWithServer(context.Background(), "172.16.10.1", model.DNSParams{RecordType: "PTR"}, addr)
	if ptrErr != nil || ptrStatus != model.StatusCompleted || len(ptrRes.Records) != 1 || ptrRes.Records[0].Value != "router.dn11." {
		t.Fatalf("unexpected PTR query result: res=%+v status=%s err=%v", ptrRes, ptrStatus, ptrErr)
	}

	truncRes, truncStatus, truncErr := runDNSWithServer(context.Background(), "trunc.dn11", model.DNSParams{RecordType: "A"}, addr)
	if truncErr != nil || truncStatus != model.StatusCompleted || tcpCalls.Load() == 0 || len(truncRes.Records) != 1 {
		t.Fatalf("expected UDP->TCP fallback on truncated response, got res=%+v status=%s err=%v tcpCalls=%d", truncRes, truncStatus, truncErr, tcpCalls.Load())
	}

	toCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, toStatus, _ := runDNSWithServer(toCtx, "slow.dn11", model.DNSParams{RecordType: "A"}, addr)
	if toStatus != model.StatusTimeout {
		t.Fatalf("expected StatusTimeout for slow DNS server, got %s", toStatus)
	}

	// Custom valid IPv4 DNSServer via Run(...) hitting local mock DNS server.
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("SplitHostPort(%q): %v", addr, err)
	}
	origPort := dnsPort
	dnsPort = port
	t.Cleanup(func() { dnsPort = origPort })

	customRes := Run(context.Background(), "t-dns-custom", "s-dns-custom", uuid.New(), model.ProbeDNS, "example.dn11", 0, model.ProbeParams{
		DNS: &model.DNSParams{RecordType: "A", DNSServer: "127.0.0.1"},
	}, nil)
	if customRes.Status != model.StatusCompleted || customRes.DNS == nil {
		t.Fatalf("Run with custom DNSServer failed: %+v", customRes)
	}
	if customRes.DNS.ServerUsed != addr || customRes.ResolvedIP != "172.16.10.1" || len(customRes.DNS.Records) != 1 {
		t.Fatalf("unexpected custom DNSServer result: res=%+v dns=%+v", customRes, customRes.DNS)
	}

	// Cover CNAME, MX, TXT, NS, SOA record value extraction + NXDOMAIN + cancelled context.
	rrCases := []struct {
		rt   string
		want string
	}{
		{"CNAME", "target.dn11."},
		{"MX", "10 mail.dn11."},
		{"TXT", "v=spf1 -all"},
		{"NS", "ns1.dn11."},
		{"SOA", "ns1.dn11. hostmaster.dn11. 2026120301 3600 600 86400 300"},
	}
	for _, tc := range rrCases {
		rRes, rStatus, rErr := runDNSWithServer(context.Background(), "example.dn11", model.DNSParams{RecordType: tc.rt}, addr)
		if rErr != nil || rStatus != model.StatusCompleted || len(rRes.Records) != 1 || rRes.Records[0].Value != tc.want {
			t.Fatalf("%s record extraction mismatch: res=%+v status=%s err=%v want=%q", tc.rt, rRes, rStatus, rErr, tc.want)
		}
	}

	nxRes, nxStatus, nxErr := runDNSWithServer(context.Background(), "nxdomain.dn11", model.DNSParams{RecordType: "A"}, addr)
	if nxErr != nil || nxStatus != model.StatusCompleted || nxRes.Rcode != "NXDOMAIN" || len(nxRes.Records) != 0 {
		t.Fatalf("expected NXDOMAIN completed with 0 records, got res=%+v status=%s err=%v", nxRes, nxStatus, nxErr)
	}

	dnsCancelCtx, dnsCancel := context.WithCancel(context.Background())
	dnsCancel()
	_, dnsCanStatus, _ := runDNSWithServer(dnsCancelCtx, "example.dn11", model.DNSParams{RecordType: "A"}, addr)
	if dnsCanStatus != model.StatusCancelled {
		t.Fatalf("expected StatusCancelled for cancelled DNS context, got %s", dnsCanStatus)
	}
}
