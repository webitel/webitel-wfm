package interceptor

import (
	"context"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// LoggingUnaryServerInterceptor returns a new unary server interceptor for logging requests.
func LoggingUnaryServerInterceptor(log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()

		ip := clientIP(ctx)
		if ip == "" {
			ip = "<not found>"
		}

		h, err := handler(ctx, req)

		// TODO: Client errors (that do not appear as an application logic error)
		// 	should be logged as DEBUG or INFO level.
		// Context-aware, so the record carries the request's trace ids.
		log.DebugContext(ctx, "processed request", slog.Any("error", err),
			slog.String("client_ip", ip),
			slog.Any("method", info.FullMethod),
			slog.String("duration", time.Since(start).String()),
		)

		return h, err
	}
}

// clientIP is the client's address as the proxies forwarded it: the first one in a list, empty when none parses,
// since the change log stores it as inet.
func clientIP(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)

	for _, key := range []string{"x-real-ip", "x-forwarded-for"} {
		for _, v := range md.Get(key) {
			first, _, _ := strings.Cut(v, ",")
			if addr, err := netip.ParseAddr(strings.TrimSpace(first)); err == nil {
				return addr.String()
			}
		}
	}

	return ""
}
