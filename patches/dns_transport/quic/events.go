// Copyright 2026, AsteriskBOX contributors
// SPDX-License-Identifier: GPL-3.0

package quic

func (t *Transport) DNSEventAddress() string      { return t.serverAddr.String() }
func (t *HTTP3Transport) DNSEventAddress() string { return t.serverAddr.String() }
