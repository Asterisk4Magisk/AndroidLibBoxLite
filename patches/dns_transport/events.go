// Copyright 2026, AsteriskBOX contributors
// SPDX-License-Identifier: GPL-3.0

package transport

import (
	"github.com/sagernet/sing-box/common/dialer"
	N "github.com/sagernet/sing/common/network"
)

func (t *UDPTransport) DNSEventAddress() string   { return t.serverAddr.String() }
func (t *TCPTransport) DNSEventAddress() string   { return t.serverAddr.String() }
func (t *TLSTransport) DNSEventAddress() string   { return t.serverAddr.String() }
func (t *HTTPSTransport) DNSEventAddress() string { return t.serverAddr.String() }

// The TCP and TLS constructors have a parameter named dialer.
func tracesDNSEgress(d N.Dialer) bool { return dialer.TracesDNSEgress(d) }
