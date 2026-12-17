package a2a

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2aclient"
	grpcv1 "github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// Normalize common gRPC endpoint spellings before applying the HTTP service
// and credential-origin policies. SDK examples also publish bare host:port.
func grpcServiceURL(raw, cardScheme string) string {
	if address, ok := strings.CutPrefix(raw, "grpcs://"); ok {
		return "https://" + address
	}
	if address, ok := strings.CutPrefix(raw, "grpc://"); ok {
		return "http://" + address
	}
	if _, port, err := net.SplitHostPort(raw); err == nil && port != "" && !strings.ContainsAny(raw, "/?#@") {
		return cardScheme + "://" + raw
	}
	return raw
}

func grpcTransport(u *url.URL, check func() error, tlsConfig *tls.Config) (string, a2aclient.FactoryOption) {
	port := u.Port()
	var cred credentials.TransportCredentials
	if u.Scheme == "https" {
		if tlsConfig == nil {
			tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		} else {
			tlsConfig = tlsConfig.Clone()
		}
		tlsConfig.ServerName = u.Hostname()
		cred = credentials.NewTLS(tlsConfig)
		if port == "" {
			port = "443"
		}
	} else {
		cred = insecure.NewCredentials()
		if port == "" {
			port = "80"
		}
	}
	// Keep the gRPC resolver fixed. Only the validated network authority can
	// become a dial address; a URL path is an optional reverse-proxy prefix.
	target := url.URL{Scheme: "passthrough", Path: "/" + net.JoinHostPort(u.Hostname(), port)}
	prefix := strings.TrimSuffix(u.EscapedPath(), "/")
	intercept := func(ctx context.Context, method string, req, reply any, conn *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if err := check(); err != nil {
			return fmt.Errorf("%w: %w", errSendPreflight, err)
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return invoke(ctx, prefix+method, req, reply, conn, opts...)
	}
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(cred),
		grpc.WithDisableRetry(),
		grpc.WithDisableServiceConfig(),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(8<<20), grpc.MaxCallSendMsgSize(8<<20)),
		grpc.WithUnaryInterceptor(intercept),
	}
	return target.String(), grpcv1.WithGRPCTransport(opts...)
}
