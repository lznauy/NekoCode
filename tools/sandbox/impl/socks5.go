package impl

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"nekocode/internal/cleanup"
)

const (
	socks5Version          = 0x05
	socks5AuthNone         = 0x00
	socks5AuthNoAcceptable = 0xff
	socks5CmdConnect       = 0x01
	socks5AtypIPv4         = 0x01
	socks5AtypDomain       = 0x03
	socks5AtypIPv6         = 0x04

	socks5RepSuccess            = 0x00
	socks5RepGeneralFailure     = 0x01
	socks5RepNotAllowed         = 0x02
	socks5RepConnectionRefused  = 0x05
	socks5RepCommandUnsupported = 0x07
	socks5RepAddrUnsupported    = 0x08
)

// serveSOCKS5 handles a single RFC 1928 SOCKS5 CONNECT connection whose first
// version byte (0x05) has already been sniffed by the egress proxy listener.
// Only domain targets (ATYP=0x03) are accepted; raw IPs are rejected so
// domain allowlists/denylists and SSRF checks in dialEgress cannot be bypassed.
func (p *egressProxy) serveSOCKS5(conn net.Conn) {
	defer cleanup.Close(conn)
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	// Greeting: NMETHODS followed by METHODS (VER=0x05 already consumed).
	var countBuf [1]byte
	if _, err := io.ReadFull(conn, countBuf[:]); err != nil {
		return
	}
	nMethods := int(countBuf[0])
	if nMethods == 0 {
		return
	}
	methods := make([]byte, nMethods)
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	supportsNoAuth := false
	for _, m := range methods {
		if m == socks5AuthNone {
			supportsNoAuth = true
			break
		}
	}
	if !supportsNoAuth {
		_, _ = conn.Write([]byte{socks5Version, socks5AuthNoAcceptable})
		return
	}
	if _, err := conn.Write([]byte{socks5Version, socks5AuthNone}); err != nil {
		return
	}

	// Request header: VER CMD RSV ATYP
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return
	}
	if hdr[0] != socks5Version {
		return
	}
	if hdr[1] != socks5CmdConnect {
		p.recordDenial("socks5", "egress denied: only SOCKS5 CONNECT is supported")
		writeSOCKS5Reply(conn, socks5RepCommandUnsupported)
		return
	}

	var host string
	switch hdr[3] {
	case socks5AtypDomain:
		var lenBuf [1]byte
		if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
			return
		}
		domainLen := int(lenBuf[0])
		if domainLen == 0 {
			p.recordDenial("socks5", "egress denied: empty SOCKS5 domain")
			writeSOCKS5Reply(conn, socks5RepNotAllowed)
			return
		}
		domainBytes := make([]byte, domainLen)
		if _, err := io.ReadFull(conn, domainBytes); err != nil {
			return
		}
		host = string(domainBytes)
	case socks5AtypIPv4:
		var ipBytes [4]byte
		if _, err := io.ReadFull(conn, ipBytes[:]); err != nil {
			return
		}
		ip := net.IP(ipBytes[:]).String()
		p.recordDenial(ip, "egress denied: SOCKS5 target must be a DNS domain")
		writeSOCKS5Reply(conn, socks5RepNotAllowed)
		return
	case socks5AtypIPv6:
		var ipBytes [16]byte
		if _, err := io.ReadFull(conn, ipBytes[:]); err != nil {
			return
		}
		ip := net.IP(ipBytes[:]).String()
		p.recordDenial(ip, "egress denied: SOCKS5 target must be a DNS domain")
		writeSOCKS5Reply(conn, socks5RepNotAllowed)
		return
	default:
		p.recordDenial("socks5", "egress denied: unsupported SOCKS5 address type")
		writeSOCKS5Reply(conn, socks5RepAddrUnsupported)
		return
	}

	var portBuf [2]byte
	if _, err := io.ReadFull(conn, portBuf[:]); err != nil {
		return
	}
	port := int(binary.BigEndian.Uint16(portBuf[:]))
	authority := net.JoinHostPort(host, strconv.Itoa(port))

	dialCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	target, err := p.transport.DialContext(dialCtx, "tcp", authority)
	cancel()
	if err != nil {
		var rejected *egressDenial
		if errors.As(err, &rejected) {
			p.recordDenial(authority, rejected.Error())
			writeSOCKS5Reply(conn, socks5RepNotAllowed)
		} else {
			p.recordDenial(authority, fmt.Sprintf("egress connection failed for %s", authority))
			writeSOCKS5Reply(conn, socks5RepConnectionRefused)
		}
		return
	}
	defer cleanup.Close(target)

	writeSOCKS5Reply(conn, socks5RepSuccess)
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
	_ = target.SetDeadline(time.Now().Add(5 * time.Minute))

	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(target, conn)
		closeWrite(target)
		close(done)
	}()
	_, _ = io.Copy(conn, target)
	closeWrite(conn)
	<-done
}

func writeSOCKS5Reply(conn net.Conn, rep byte) {
	// VER REP RSV ATYP(IPv4) BND.ADDR(0.0.0.0) BND.PORT(0)
	_, _ = conn.Write([]byte{socks5Version, rep, 0x00, socks5AtypIPv4, 0, 0, 0, 0, 0, 0})
}
