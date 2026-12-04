"""Adapt a writable upstream checkout for shared Android JNI/CLI use."""
import json
import re
import shutil
import stat
import subprocess
from pathlib import Path

ENVIRONMENT = 'github.com/sagernet/sing-box/common/androidcli'

# Files injected verbatim into the staged upstream checkout as
# (source-relative-to-repo, destination-relative-to-staged-core). The libbox
# AAR gains the custom URL test (urlTestWithOptions) without any change to
# reF1nd/sing-box itself.
INJECTED_FILES = (
    ('patches/process/flow_owner.go', 'common/process/asterisk_flow_owner.go'),
    ('patches/protocol_socks/flow.go', 'protocol/socks/asterisk_flow.go'),
    ('patches/daemon/proxy_ip_probe.go', 'daemon/proxy_ip_probe.go'),
    ('patches/daemon/dns_events.go', 'daemon/dns_events.go'),
    ('patches/daemon/dns_events.proto', 'daemon/dns_events.proto'),
    ('patches/daemon/dns_events.pb.go', 'daemon/dns_events.pb.go'),
    ('patches/daemon/dns_events_grpc.pb.go', 'daemon/dns_events_grpc.pb.go'),
    ('patches/dns/events.go', 'dns/asterisk_dns_events.go'),
    ('patches/dialer/dns_egress.go', 'common/dialer/asterisk_dns_egress.go'),
    ('patches/experimental_libbox/dns_events.go', 'experimental/libbox/dns_events.go'),
    ('patches/daemon/proxy_ip_probe.proto', 'daemon/proxy_ip_probe.proto'),
    ('patches/daemon/proxy_ip_probe.pb.go', 'daemon/proxy_ip_probe.pb.go'),
    ('patches/daemon/proxy_ip_probe_grpc.pb.go', 'daemon/proxy_ip_probe_grpc.pb.go'),
    ('patches/experimental_libbox/proxy_ip_probe.go', 'experimental/libbox/proxy_ip_probe.go'),
    ('patches/daemon/url_test_options.go', 'daemon/url_test_options.go'),
    ('patches/daemon/url_test_http3.go', 'daemon/url_test_http3.go'),
    ('patches/daemon/url_test_http3_stub.go', 'daemon/url_test_http3_stub.go'),
    ('patches/experimental_libbox/url_test_options.go', 'experimental/libbox/url_test_options.go'),
    ('patches/dns_systemconfig/source_managed.go', 'dns/transport/local/systemconfig/source_managed.go'),
    ('patches/experimental_libbox/command_server_plugins.go', 'experimental/libbox/command_server_plugins.go'),
)

def bridge_udp_patches():
    direct = 'protocol/direct/outbound.go'
    route = 'route/route.go'
    yield 'route/conn.go', 'import (', 'import (\n\t"github.com/sagernet/sing-box/common/androidcli/flowmeta"'
    yield 'route/conn.go', 'remotePacketConn = bufio.NewUnbindPacketConn(remoteConn)', (
        'remotePacketConn = bufio.NewUnbindPacketConnWithReadBuffer(remoteConn, flowmeta.HasUDPContext(ctx))')
    yield route, '\t"slices"', '\t"slices"\n\t"strconv"'
    yield route, '''	if routeOptions.OverrideAddress.IsValid() {
		metadata.Destination = M.Socksaddr{
			Addr: routeOptions.OverrideAddress.Addr,''', '''	if routeOptions.OverrideAddress.IsValid() {
		address := routeOptions.OverrideAddress.Addr
		if index, err := strconv.ParseUint(address.Zone(), 10, 32); err == nil && index != 0 {
			if iface, err := net.InterfaceByIndex(int(index)); err == nil {
				address = address.WithZone(iface.Name)
			}
		}
		metadata.Destination = M.Socksaddr{
			Addr: address,'''
    yield 'common/dialer/default.go', 'func (d *DefaultDialer) ListenPacket(', '''// BridgeUDPShareable reports whether one socket can represent multiple flows.
func (d *DefaultDialer) BridgeUDPShareable() bool {
	return d.autoDetectBindFunc == nil && d.networkStrategy == nil &&
		(d.powerManager == nil || d.powerManager.Recorder() == nil)
}

func (d *DefaultDialer) ListenPacket('''
    yield direct, 'func (h *Outbound) ListenPacket(', '''func (h *Outbound) bridgeUDPShareable() bool {
	d, ok := common.Cast[*dialer.DefaultDialer](h.dialer)
	return ok && d.BridgeUDPShareable()
}

func (h *Outbound) ListenPacket('''
    yield direct, 'import (', 'import (\n\t"github.com/sagernet/sing-box/common/androidcli/flowmeta"'
    yield direct, '\tconn, err := h.dialer.ListenPacket(ctx, destination)', '''	listen := func() (net.PacketConn, error) {
		return h.dialer.ListenPacket(ctx, destination)
	}
	if flowmeta.HasUDPContext(ctx) && h.proxyProto == 0 && destination.IsIP() && h.bridgeUDPShareable() {
		return flowmeta.ListenUDP(ctx, h, destination.AddrPort(), listen)
	}
	conn, err := listen()'''
    yield direct, '\tconn, destinationAddress, err := h.dialer.ListenPacketWithDestination(ctx, destination)', '''	if flowmeta.HasUDPContext(ctx) && h.proxyProto == 0 && destination.IsIP() && h.bridgeUDPShareable() {
		conn, err := flowmeta.ListenUDP(ctx, h, destination.AddrPort(), func() (net.PacketConn, error) {
			return h.dialer.ListenPacket(ctx, destination)
		})
		if err != nil {
			return nil, netip.Addr{}, err
		}
		return iponly.NewPacketConn(h.logger, conn), netip.Addr{}, nil
	}
	conn, destinationAddress, err := h.dialer.ListenPacketWithDestination(ctx, destination)'''
    yield direct, '\tconn, newDestination, err := h.dialer.ListenSerialNetworkPacket(ctx, destination, destinationAddresses, networkStrategy)', '''	sameDestination := len(destinationAddresses) == 0 || len(destinationAddresses) == 1 && destinationAddresses[0] == destination.Addr
	if flowmeta.HasUDPContext(ctx) && h.proxyProto == 0 && destination.IsIP() && sameDestination && networkStrategy == nil && h.bridgeUDPShareable() {
		conn, err := flowmeta.ListenUDP(ctx, h, destination.AddrPort(), func() (net.PacketConn, error) {
			conn, _, err := h.dialer.ListenSerialNetworkPacket(ctx, destination, destinationAddresses, networkStrategy)
			return conn, err
		})
		if err != nil {
			return nil, netip.Addr{}, err
		}
		return iponly.NewPacketConn(h.logger, conn), netip.Addr{}, nil
	}
	conn, newDestination, err := h.dialer.ListenSerialNetworkPacket(ctx, destination, destinationAddresses, networkStrategy)'''


def proxy_ip_patches():
    yield (
        'daemon/server.go',
        '\tRegisterStartedServiceServer(server, startedService)',
        '\tRegisterStartedServiceServer(server, startedService)\n\tRegisterProxyIPProbe(server, startedService, ".")',
    )
    yield (
        'experimental/libbox/command_server.go',
        '\tdaemon.RegisterStartedServiceServer(s.grpcServer, s.StartedService)',
        '\tdaemon.RegisterStartedServiceServer(s.grpcServer, s.StartedService)\n'
        '\tdaemon.RegisterProxyIPProbe(s.grpcServer, s.StartedService, sBasePath)',
    )
    urltest = 'protocol/group/urltest.go'
    balance = 'protocol/group/loadbalance.go'
    selector = 'protocol/group/selector.go'
    block = 'protocol/block/outbound.go'
    for path in (urltest, balance, selector, block):
        yield (path, 'import (', 'import (\n\t"github.com/sagernet/sing-box/common/androidcli/proxyip"')

    for receiver, path in (('URLTest', urltest), ('LoadBalance', balance)):
        for method, args, result in (
            ('DialContext', 'network string, destination M.Socksaddr', 'net.Conn'),
            ('ListenPacket', 'destination M.Socksaddr', 'net.PacketConn'),
        ):
            head = f'func (s *{receiver}) {method}(ctx context.Context, {args}) ({result}, error) {{'
            yield (path, head + '\n\ts.group.Touch()', head + '\n'
                   '\treadOnly := proxyip.ReadOnly(ctx)\n'
                   '\tif !readOnly {\n\t\ts.group.Touch()\n\t}')
    for network in ('network', 'N.NetworkUDP'):
        head = f'outbound := s.group.Unwrap(&metadata, true)\n\tif outbound == nil || !common.Contains(outbound.Network(), {network})'
        yield (balance, head, head.replace('Unwrap(&metadata, true)', 'dialOutbound(&metadata, readOnly)'))

    for path in (urltest, balance):
        for method, args in (
            ('NewConn', 'conn, interrupt.IsExternalConnectionFromContext(ctx), interrupt.IsResourceDownloadFromContext(ctx)'),
            ('NewPacketConn', 'conn, interrupt.IsExternalConnectionFromContext(ctx), interrupt.IsResourceDownloadFromContext(ctx)'),
        ):
            head = 'if err == nil {\n\t\treturn s.group.interruptGroup.' + method + '(' + args + '), nil\n\t}'
            head += '\n\ts.logger.ErrorContext(ctx, err)'
            yield (path, head, 'if readOnly {\n\t\treturn conn, err\n\t}\n\t' + head)

    for method, params, args, result in (
        ('DialContext', 'network string, destination M.Socksaddr', 'network, destination', 'net.Conn'),
        ('ListenPacket', 'destination M.Socksaddr', 'destination', 'net.PacketConn'),
    ):
        head = f'func (s *Selector) {method}(ctx context.Context, {params}) ({result}, error) {{'
        call = f'\n\tconn, err := s.selected.Load().{method}(ctx, {args})'
        yield (selector, head + call, head + call + '\n\tif proxyip.ReadOnly(ctx) {\n\t\treturn conn, err\n\t}')
        head = f'func (h *Outbound) {method}(ctx context.Context, {params}) ({result}, error) {{'
        yield (block, head, head + '\n\tif proxyip.ReadOnly(ctx) {\n\t\treturn nil, proxyip.ErrBlocked\n\t}')

    yield (balance, '\tstrategyFn      strategyFn\n',
           '\tstrategyFn      strategyFn\n\tprobeStrategy   func(*adapter.InboundContext) adapter.Outbound\n')
    unwrap = 'func (g *LoadBalanceGroup) Unwrap(metadata *adapter.InboundContext, touch bool) adapter.Outbound {'
    yield (balance, unwrap,
           '''func (g *LoadBalanceGroup) dialOutbound(metadata *adapter.InboundContext, readOnly bool) adapter.Outbound {
	if readOnly {
		return g.probeStrategy(metadata)
	}
	return g.Unwrap(metadata, true)
}

func (g *LoadBalanceGroup) bindStrategy(pick func(*adapter.InboundContext, bool, outboundMatcher, bool) adapter.Outbound) strategyFn {
	g.probeStrategy = func(metadata *adapter.InboundContext) adapter.Outbound {
		return pick(metadata, false, nil, true)
	}
	return func(metadata *adapter.InboundContext, touch bool, matcher outboundMatcher) adapter.Outbound {
		return pick(metadata, touch, matcher, false)
	}
}

''' + unwrap)
    strategy_args = 'metadata *adapter.InboundContext, touch bool, matcher outboundMatcher'
    for first_line in (
        'idxMutex.Lock()',
        'outbounds := g.loadOutbounds()\n\t\tkey := hash.Hash(getKey(metadata))',
        'outbounds := g.loadOutbounds()\n\t\tkey := hash.Hash(getKeyWithSrcAndDst(metadata))',
    ):
        anchor = f'\treturn func({strategy_args}) adapter.Outbound {{\n\t\t{first_line}'
        yield (balance, anchor, anchor.replace('return func(', 'return g.bindStrategy(func(')
               .replace('matcher outboundMatcher)', 'matcher outboundMatcher, readOnly bool)'))
    next_fallback = 'func (g *LoadBalanceGroup) nextFallback(outbounds []adapter.Outbound, metadata *adapter.InboundContext, touch bool, matcher outboundMatcher)'
    yield (balance, next_fallback, next_fallback.replace('matcher outboundMatcher)', 'matcher outboundMatcher, readOnly bool)'))
    yield (balance, 'if matcher == nil || touch {\n\t\tg.fallbackIdx.Store(nextIndex)',
           'if !readOnly && (matcher == nil || touch) {\n\t\tg.fallbackIdx.Store(nextIndex)')
    for next_strategy in ('strategyConsistentHashing', 'strategyStickySessions'):
        yield (balance, 'return g.nextFallback(outbounds, metadata, touch, matcher)\n\t}\n}\n\nfunc ' + next_strategy,
               'return g.nextFallback(outbounds, metadata, touch, matcher, readOnly)\n\t})\n}\n\nfunc ' + next_strategy)
    yield (balance, 'if matcher == nil {\n\t\t\tcachedTag, has = lruCache.Get(key)',
           'if readOnly {\n\t\t\tcachedTag, has = lruCache.PeekReadOnly(key)\n'
           '\t\t} else if matcher == nil {\n\t\t\tcachedTag, has = lruCache.Get(key)')
    yield (balance, 'if matcher != nil {\n\t\t\t\tlruCache.Get(key)',
           'if !readOnly && matcher != nil {\n\t\t\t\tlruCache.Get(key)')
    for loop in ('for range attempts {\n\t\t\tproxy := outbounds[selectIndex(key, length)]',
                 'for _, proxy := range outbounds {'):
        anchor = (loop + '\n\t\t\tif g.aliveForMetadata(proxy, metadata) {\n'
                  '\t\t\t\tmatched := matcher == nil || matcher(proxy)\n\t\t\t\tlruCache.Add(key, proxy.Tag())')
        yield (balance, anchor, anchor.replace('\t\t\t\tlruCache.Add(key, proxy.Tag())',
               '\t\t\t\tif !readOnly {\n\t\t\t\t\tlruCache.Add(key, proxy.Tag())\n\t\t\t\t}'))
    yield (balance, '\t\tlruCache.Add(key, fbProxy.Tag())',
           '\t\tif !readOnly {\n\t\t\tlruCache.Add(key, fbProxy.Tag())\n\t\t}')
    yield (balance, '\t\treturn fbProxy\n\t}\n}', '\t\treturn fbProxy\n\t})\n}')


def dns_event_patches():
    event = ENVIRONMENT + '/dnsevents'
    for path in (
        'dns/router.go', 'dns/client_truncate.go',
        'dns/transport/group.go', 'dns/transport/multiplexer.go', 'dns/transport/udp.go',
        'protocol/dns/handle.go', 'route/dns.go',
    ):
        yield path, 'import (', f'import (\n\t"{event}"'
    for path in (
        'dns/transport/multiplexer.go',
        'protocol/group/selector.go', 'protocol/group/urltest.go', 'protocol/group/loadbalance.go',
    ):
        yield path, 'import (', 'import (\n\t"github.com/sagernet/sing-box/common/dialer"'

    for path, anchor, call in (
        ('daemon/server.go', 'RegisterProxyIPProbe(server, startedService, ".")',
         'RegisterDNSEvents(server, startedService, ".")'),
        ('experimental/libbox/command_server.go',
         'daemon.RegisterProxyIPProbe(s.grpcServer, s.StartedService, sBasePath)',
         'daemon.RegisterDNSEvents(s.grpcServer, s.StartedService, sBasePath)'),
    ):
        yield path, anchor, anchor + '\n\t' + call

    router = 'dns/router.go'
    yield router, 'type Router struct {', 'type Router struct {\n\tdnsEvents dnsevents.Feed\n\tdnsEventFindProcess bool'
    register_router = '\tservice.MustRegister[adapter.DNSRouter](ctx, dnsRouter)'
    yield 'box.go', register_router, '\tdnsRouter.SetDNSEventFindProcess(routeOptions.FindProcess)\n' + register_router
    yield router, '\t\tmonitor.Start("initialize DNS client")', (
        '\t\tr.dnsEvents.StartCollection()\n\t\tmonitor.Start("initialize DNS client")'
    )
    yield router, '\t\t\tr.closing = true', '\t\t\tr.closing = true\n\t\t\tr.dnsEvents.Close()'
    yield (router, '\t\tcallback(earlyResponse, err)\n\t\treturn',
           '\t\tdnsevents.ForRequest(ctx, message).Record(earlyResponse, dnsevents.Origin{Source: "local"})\n'
           '\t\tcallback(earlyResponse, err)\n\t\treturn')
    for ending in ('\n\t\t})', '\n\t\t}()'):
        call = 'r.finishExchangeAsync(message, options, transport, response, exchangeErr, callback)' + ending
        yield router, call, call.replace('Async(message', 'Async(ctx, message')
    yield (router, 'r.finishExchangeAsync(message, options, result.transport,',
           'r.finishExchangeAsync(ctx, message, options, result.transport,')
    yield (router, 'func (r *Router) finishExchangeAsync(message *mDNS.Msg,',
           'func (r *Router) finishExchangeAsync(ctx context.Context, message *mDNS.Msg,')
    anchor = '\tif !options.DisableReverseMapping {\n\t\tr.recordReverseMapping(message, response, transport)\n\t}\n\tcallback(response, nil)'
    yield (router, anchor,
           '\tif transport == nil {\n'
           '\t\tdnsevents.ForRequest(ctx, message).Record(response, dnsevents.Origin{Source: "local"})\n'
           '\t}\n' + anchor)

    client = 'dns/client.go'
    yield (client, '\t"github.com/sagernet/sing-box/adapter"\n',
           f'\t"github.com/sagernet/sing-box/adapter"\n\t"{event}"\n')
    yield (client, '\t"github.com/sagernet/sing-box/common/compatible"\n',
           '\t"github.com/sagernet/sing-box/common/compatible"\n\t"github.com/sagernet/sing-box/common/dialer"\n')
    yield client, 'type exchangeOperation struct {', 'type exchangeOperation struct {\n\tdnsEvent        *dnsevents.Observation'
    yield (client, 'allowWait bool) (*exchangeOperation, *dns.Msg, exchangeStatus, error) {\n\terr := ctx.Err()',
           'allowWait bool) (*exchangeOperation, *dns.Msg, exchangeStatus, error) {\n'
           '\tobservation := dnsevents.ForRequest(ctx, message)\n\terr := ctx.Err()')
    yield (client, '\t\treturn nil, FixedResponseStatus(message, dns.RcodeSuccess), exchangeDone, nil',
           '\t\tresponse := FixedResponseStatus(message, dns.RcodeSuccess)\n'
           '\t\tobservation.Record(response, dnsevents.Origin{Source: "local"})\n'
           '\t\treturn nil, response, exchangeDone, nil')
    yield client, '\toperation := &exchangeOperation{', '\toperation := &exchangeOperation{\n\t\tdnsEvent:        observation,'
    yield (client, '\t\t\t\tresponse.Id = message.Id\n\t\t\t\treturn nil, response, exchangeDone, nil',
           '\t\t\t\tresponse.Id = message.Id\n'
           '\t\t\t\tobservation.Record(response, dnsevents.Origin{Source: "cache"})\n'
           '\t\t\t\treturn nil, response, exchangeDone, nil')
    yield (client, '\toperation.ctx = adapter.ContextWithDNSTransportTag(',
           '\tctx = dnsevents.WithAttempt(ctx, observation)\n'
           '\tif dnsevents.ObservationEnabled() {\n\t\tctx = dialer.WithoutDNSEgress(ctx)\n\t}\n'
           '\toperation.ctx = adapter.ContextWithDNSTransportTag(')
    yield (client, '\tlogExchangedResponse(c.logger, ctx, response, timeToLive)\n\treturn response, nil',
           '\tlogExchangedResponse(c.logger, ctx, response, timeToLive)\n'
           '\tif operation.dnsEvent != nil {\n'
           '\t\toperation.dnsEvent.Record(response, DNSEventOrigin(transport))\n'
           '\t}\n\treturn response, nil')

    # Retain the actual child transport when a DNS group races servers.
    group = 'dns/transport/group.go'
    yield group, '\t\ttag      string\n\t\terr      error', '\t\ttag      string\n\t\ttransport adapter.DNSTransport\n\t\terr      error'
    yield (group, 'result{nil, tag, E.New("DNS server not found: ", tag)}',
           'result{tag: tag, err: E.New("DNS server not found: ", tag)}')
    yield group, 'result{response, tag, err}', 'result{response: response, tag: tag, transport: transport, err: err}'
    yield (group, '\t\t\t\tt.logger.DebugContext(ctx, "fastest response from ", r.tag)',
           '\t\t\t\tt.logger.DebugContext(ctx, "fastest response from ", r.tag)\n'
           '\t\t\t\tif observation := dnsevents.Attempt(ctx); observation != nil {\n'
           '\t\t\t\t\tobservation.Record(r.response, dns.DNSEventOrigin(r.transport))\n\t\t\t\t}')
    base = 'dns/transport_adapter.go'
    yield (base, '\ttransportType string\n\ttransportTag  string\n\tdependencies  []string\n\treferences    []string',
           '\ttransportType  string\n\ttransportTag   string\n\tdependencies   []string\n\treferences     []string\n\tdnsEventDirect bool')
    yield base, 'func (a *TransportAdapter) Type() string {', (
        'func (a *TransportAdapter) DNSEventDirect() bool { return a.dnsEventDirect }\n\n'
        'func (a *TransportAdapter) Type() string {')
    anchor = ('\t\ttransportType: transportType,\n\t\ttransportTag:  transportTag,\n'
              '\t\tdependencies:  dependencies,\n\t\treferences:    references,\n'
              '\t}\n}\n\nfunc (a *TransportAdapter) DNSEventDirect')
    yield base, anchor, (
        '\t\ttransportType:  transportType,\n\t\ttransportTag:   transportTag,\n'
        '\t\tdependencies:   dependencies,\n\t\treferences:     references,\n'
        '\t\tdnsEventDirect: remoteOptions.Detour == "",\n'
        '\t}\n}\n\nfunc (a *TransportAdapter) DNSEventDirect')
    for path, receiver in (
        ('udp.go', 'UDPTransport'), ('tcp.go', 'TCPTransport'), ('tls.go', 'TLSTransport'),
        ('https.go', 'HTTPSTransport'), ('quic/quic.go', 'Transport'), ('quic/http3.go', 'HTTP3Transport'),
    ):
        anchor = f'func (t *{receiver}) Exchange(ctx context.Context,'
        yield ('dns/transport/' + path, anchor,
               f'func (t *{receiver}) DNSEventAddress() string {{ return t.serverAddr.String() }}\n\n' + anchor)

    # Only DNS transports request egress tracing. Reuse each group's actual
    # connection selection and interrupt lifecycle for those dials.
    dialer_options = 'common/dialer/dialer.go'
    yield dialer_options, '\tDefaultOutbound         bool\n', '\tDefaultOutbound         bool\n\tTraceDNSEgress          bool\n'
    yield (dialer_options, '\t\tdetour.disableGSO = udpgso.Disabled(dialOptions.UDPGSO)\n',
           '\t\tdetour.disableGSO = udpgso.Disabled(dialOptions.UDPGSO)\n'
           '\t\tif options.TraceDNSEgress {\n\t\t\tdialer = &dnsDetourDialer{detour}\n\t\t}\n')
    remote = 'dns/transport_dialer.go'
    signature = 'func NewRemoteDialer(ctx context.Context, options option.RemoteDNSServerOptions) (N.Dialer, error) {'
    yield (remote, signature, signature + """
	return newRemoteDialer(ctx, options, false)
}

func NewRemoteDialerWithDNSEgress(ctx context.Context, options option.RemoteDNSServerOptions) (N.Dialer, error) {
	return newRemoteDialer(ctx, options, true)
}

func newRemoteDialer(ctx context.Context, options option.RemoteDNSServerOptions, traceEgress bool) (N.Dialer, error) {""")
    yield (remote, 'RemoteIsDomain: options.ServerIsDomain(),',
           'RemoteIsDomain: options.ServerIsDomain(),\n\t\tTraceDNSEgress: traceEgress,')
    for transport in ('udp', 'tcp', 'tls'):
        yield (f'dns/transport/{transport}.go', 'dns.NewRemoteDialer(ctx,',
               'dns.NewRemoteDialerWithDNSEgress(ctx,')
    selector = 'protocol/group/selector.go'
    yield (selector, '\tconn, err := s.selected.Load().DialContext(ctx, network, destination)',
           '\tselected := s.selected.Load()\n\tconn, err := selected.DialContext(ctx, network, destination)')
    for name, receiver, selected in (
        ('selector', 'Selector', 'selected'), ('urltest', 'URLTest', 'outbound'), ('loadbalance', 'LoadBalance', 'outbound'),
    ):
        path = 'protocol/group/' + name + '.go'
        signature = 'ctx context.Context, network string, destination M.Socksaddr'
        result = '(net.Conn, error)'
        header = f'func (s *{receiver}) DialContext({signature}) {result} {{'
        yield (path, header, header +
               '\n\treturn s.dialContext(ctx, network, destination, nil)\n}\n\n'
               f'func (s *{receiver}) DialContextWithDNSEgress({signature}, trace *dialer.DNSEgressTrace) {result} {{\n'
               '\treturn s.dialContext(ctx, network, destination, trace)\n}\n\n'
               f'func (s *{receiver}) dialContext({signature}, trace *dialer.DNSEgressTrace) {result} {{')
        anchor = f'\tconn, err := {selected}.DialContext(ctx, network, destination)'
        yield (path, anchor, '\tvar conn net.Conn\n\tvar err error\n'
               '\tif trace == nil {\n'
               f'\t\tconn, err = {selected}.DialContext(ctx, network, destination)\n'
               '\t} else {\n'
               f'\t\tconn, err = dialer.DialOutboundWithDNSEgress(ctx, {selected}, network, destination, trace)\n'
               '\t}')

    mux = 'dns/transport/multiplexer.go'
    yield mux, 'type queryMultiplexerOptions struct {', 'type queryMultiplexerOptions struct {\n\ttraceDNSEgress bool'
    for transport in ('udp', 'tcp', 'tls'):
        path = f'dns/transport/{transport}.go'
        if transport != 'udp':
            yield (path, 'adapter dns.TransportAdapter, dialer N.Dialer,',
                   'adapter dns.TransportAdapter, dialerInstance N.Dialer,')
        if transport == 'tcp':
            yield path, '\t\tdialer:           dialer,', '\t\tdialer:           dialerInstance,'
        if transport == 'tls':
            yield path, 'tls.NewDialer(dialer, tlsConfig)', 'tls.NewDialer(dialerInstance, tlsConfig)'
        anchor = 't.multiplexer = newQueryMultiplexer(queryMultiplexerOptions{'
        yield path, anchor, anchor + '\n\t\ttraceDNSEgress: dialer.TracesDNSEgress(dialerInstance),'
    yield (mux, 'type multiplexConn struct {\n\tnet.Conn\n',
           'type multiplexConn struct {\n\tnet.Conn\n\tdnsEventEgress dnsevents.Egress\n')
    yield mux, '\tretryCtx    context.Context', '\tretryCtx    context.Context\n\tdnsEvent *dnsevents.Observation'
    for fn in (
        'exchangeSingle(ctx context.Context, message *mDNS.Msg, callback func(response *mDNS.Msg, err error))',
        'dialConn(ctx context.Context) (*multiplexConn, error)',
    ):
        anchor = f'func (m *queryMultiplexer) {fn} {{\n\tconn, err := m.options.dial(ctx)'
        yield (mux, anchor, anchor.replace('\tconn, err', '\tdialContext, trace := dialer.TrackDNSEgress(ctx, m.options.traceDNSEgress)\n\tconn, err')
                                  .replace('m.options.dial(ctx)', 'm.options.dial(dialContext)'))
    yield (mux, '\t\tresponse.Id = message.Id\n\t\tcallback(response, nil)',
           '\t\tresponse.Id = message.Id\n'
           '\t\tif egress := trace.Egress(conn); egress.Route != "" {\n'
           '\t\t\tdnsevents.Attempt(ctx).Record(response, dnsevents.Origin{Egress: egress})\n\t\t}\n'
           '\t\tcallback(response, nil)')
    yield mux, '&multiplexConn{Conn: conn}', '&multiplexConn{Conn: conn, dnsEventEgress: trace.Egress(conn)}'
    yield (mux, '\t\tcallback:  callback,\n\t}',
           '\t\tcallback:  callback,\n\t}\n'
           '\tif conn.dnsEventEgress.Route != "" {\n\t\tpending.dnsEvent = dnsevents.Attempt(ctx)\n\t}')
    yield (mux, '\t\tresponse.Id = pending.message.Id',
           '\t\tresponse.Id = pending.message.Id\n'
           '\t\tpending.dnsEvent.Record(response, dnsevents.Origin{Egress: pending.conn.dnsEventEgress})')
    udp = 'dns/transport/udp.go'
    yield (udp, '\tconn, err := t.dialer.DialContext(ctx, N.NetworkTCP, t.serverAddr)',
           '\tdialContext, trace := dialer.TrackDNSEgress(ctx, t.multiplexer.options.traceDNSEgress)\n'
           '\tconn, err := t.dialer.DialContext(dialContext, N.NetworkTCP, t.serverAddr)')
    yield (udp, '\t\treturn nil, E.Cause(err, "read response")\n\t}\n\treturn response, nil',
           '\t\treturn nil, E.Cause(err, "read response")\n\t}\n'
           '\tdnsevents.Attempt(ctx).Record(response, dnsevents.Origin{Scheme: "tcp", Egress: trace.Egress(conn)})\n'
           '\treturn response, nil')

    truncate = 'dns/client_truncate.go'
    anchor = 'func TruncateDNSMessage(request *dns.Msg, response *dns.Msg, frontHeadroom int, rearHeadroom int) (*buf.Buffer, error) {'
    yield (truncate, anchor, anchor + '''
	return TruncateDNSMessageWithEvent(request, response, frontHeadroom, rearHeadroom, nil)
}

func TruncateDNSMessageWithEvent(request *dns.Msg, response *dns.Msg, frontHeadroom int, rearHeadroom int, observation *dnsevents.Observation) (*buf.Buffer, error) {''')
    yield (truncate, '\t\tbuffer.Release()\n\t\treturn nil, err', '\t\tbuffer.Release()\n'
           '\t\tobservation.Finish(response, nil, err)\n\t\treturn nil, err')
    yield (truncate, '\tcommon.Must1(buffer.Write(rawMessage))', '\tcommon.Must1(buffer.Write(rawMessage))\n'
           '\tobservation.Finish(response, compressedResponse, nil)')

    handle = 'protocol/dns/handle.go'
    yield (handle, '\t\tmetadataInQuery := metadata\n\t\trouter.ExchangeAsync(adapter.WithContext(ctx, &metadataInQuery),',
           '\t\tmetadataInQuery := metadata\n'
           '\t\tctx, observation := dns.BeginClientDNSEvent(ctx, router, &message, &metadataInQuery)\n'
           '\t\trouter.ExchangeAsync(adapter.WithContext(ctx, &metadataInQuery),')
    yield (handle, '\t\t\t\tconn.Close()\n\t\t\t\treturn',
           '\t\t\t\tobservation.Finish(nil, nil, err)\n\t\t\t\tconn.Close()\n\t\t\t\treturn')
    yield (handle, 'go writeStreamResponse(conn, &writeAccess, response)',
           'go writeStreamResponse(conn, &writeAccess, response, observation)')
    yield (handle, 'func writeStreamResponse(conn net.Conn, writeAccess *sync.Mutex, response *mDNS.Msg) {',
           'func writeStreamResponse(conn net.Conn, writeAccess *sync.Mutex, response *mDNS.Msg, observation *dnsevents.Observation) {')
    yield (handle, '\tif err != nil {\n\t\treturn\n\t}\n\tcommon.Must1(responseBuffer.Write(rawMessage))',
           '\tif err != nil {\n\t\tobservation.Finish(response, nil, err)\n\t\treturn\n\t}\n'
           '\tobservation.Finish(response, compressedResponse, nil)\n\tcommon.Must1(responseBuffer.Write(rawMessage))')

    route = 'route/dns.go'
    yield (route, '\tr.dns.ExchangeAsync(adapter.WithContext(ctx, &metadata),',
           '\tctx, observation := dns.BeginClientDNSEvent(ctx, r.dns, &message, &metadata)\n'
           '\tr.dns.ExchangeAsync(adapter.WithContext(ctx, &metadata),')
    yield (route, '\t\t\texchangeErr = r.writeDNSPacketResponse(&message, response, writer, destination)\n\t\t}',
           '\t\t\texchangeErr = r.writeDNSPacketResponse(&message, response, writer, destination, observation)\n'
           '\t\t} else {\n\t\t\tobservation.Finish(nil, nil, exchangeErr)\n\t\t}')
    yield (route, 'writer N.PacketWriter, destination M.Socksaddr) error {\n\tresponseBuffer, err := dns.TruncateDNSMessage('
           'message, response, N.CalculateFrontHeadroom(writer), N.CalculateRearHeadroom(writer))',
           'writer N.PacketWriter, destination M.Socksaddr, observation *dnsevents.Observation) error {\n'
           '\tresponseBuffer, err := dns.TruncateDNSMessageWithEvent('
           'message, response, N.CalculateFrontHeadroom(writer), N.CalculateRearHeadroom(writer), observation)')


def patch_dns_packet_handlers(core):
    file = core / 'protocol/dns/handle.go'
    text = file.read_text(encoding='utf-8')
    start = text.index('func NewDNSPacketConnection(')
    split = text.index('func newDNSPacketConnection(', start)
    head = text[:start]
    anchor = 'func(response *mDNS.Msg, err error) {\n\t\t\t\tif err != nil {\n\t\t\t\t\tcancel(err)'
    for section in (text[start:split], text[split:]):
        section = replace_once(section, '\t\t\tmetadataInQuery := metadata\n\t\t\trouter.ExchangeAsync(',
                               '\t\t\tmetadataInQuery := metadata\n'
                               '\t\t\tctx, observation := dns.BeginClientDNSEvent(ctx, router, &message, &metadataInQuery)\n'
                               '\t\t\trouter.ExchangeAsync(')
        section = replace_once(section, anchor, anchor.replace('\t\t\t\t\tcancel(err)',
                               '\t\t\t\t\tobservation.Finish(nil, nil, err)\n\t\t\t\t\tcancel(err)'))
        head += replace_once(section, 'dns.TruncateDNSMessage(&message, response, frontHeadroom, rearHeadroom)',
                             'dns.TruncateDNSMessageWithEvent(&message, response, frontHeadroom, rearHeadroom, observation)')
    file.write_text(head, encoding='utf-8')


# Surgical text patches applied to staged upstream files, as
# (destination-relative-to-staged-core, old, new). Each old snippet must
# occur exactly once; an upstream bump that moves it fails the build loudly
# and a human re-verifies the anchor.
#
# daemon/started_service.go: bridge the stock URLTest gRPC handler (shared by
# the in-process CommandServer and the CLI api service) to the injected
# custom measurement when the request carries the options envelope (urltest
# group targets stay on the stock CheckOutbounds path).
PATCHES = (
    # TPROXY UDP's OriginDestination is its listener address. Ownership needs
    # the actual packet destination, before the router rewrites it.
    (
        'route/process_cache.go',
        '\t"github.com/sagernet/sing-box/adapter"\n',
        '\t"github.com/sagernet/sing-box/adapter"\n'
        '\tC "github.com/sagernet/sing-box/constant"\n',
    ),
    (
        'route/process_cache.go',
        '\tif metadata.OriginDestination.IsValid() {\n',
        '\tif metadata.InboundType == C.TypeTProxy && metadata.Destination.IsIP() {\n'
        '\t\toriginDestination = metadata.Destination.AddrPort()\n'
        '\t} else if metadata.OriginDestination.IsValid() {\n',
    ),
    (
        'protocol/socks/inbound.go',
        'func NewInbound(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.SocksInboundOptions) (adapter.Inbound, error) {\n',
        'func NewInbound(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.SocksInboundOptions) (adapter.Inbound, error) {\n'
        '\tfor _, user := range options.Users {\n\t\tif user.Username == "__asterisk_flow_v1" {\n\t\t\treturn newFlowInbound(ctx, router, logger, tag, options, user.Password)\n\t\t}\n\t}\n',
    ),
    (
        'route/process_cache.go',
        'func (r *Router) searchProcessInfo(ctx context.Context, metadata *adapter.InboundContext) {\n',
        'func (r *Router) searchProcessInfo(ctx context.Context, metadata *adapter.InboundContext) {\n'
        '\tif metadata.ProcessInfo != nil && r.network != nil {\n\t\tprocess.CompleteFlowOwner(metadata.ProcessInfo, r.network.PackageManager())\n\t}\n',
    ),
    *bridge_udp_patches(),
    *proxy_ip_patches(),
    *dns_event_patches(),
    (
        'daemon/started_service.go',
        '''\toutboundTag := request.OutboundTag
\toutbound, isLoaded := boxService.outboundManager.Outbound(outboundTag)''',
        '''\toutboundTag := request.OutboundTag
\tif urlTestOptionsHandled, urlTestOptionsErr := s.handleURLTestOptions(ctx, request); urlTestOptionsHandled {
\t\tif urlTestOptionsErr != nil {
\t\t\treturn nil, urlTestOptionsErr
\t\t}
\t\treturn &emptypb.Empty{}, nil
\t}
\toutbound, isLoaded := boxService.outboundManager.Outbound(outboundTag)''',
    ),
    # Android has no resolv.conf; standalone ROOT supplies the physical
    # network's DNS servers through its own observer instead.
    (
        'dns/transport/local/systemconfig/source_resolv.go',
        'func (s *Source) Configuration() *Config {\n',
        'func (s *Source) Configuration() *Config {\n'
        '\tif config := managedConfiguration(); config != nil {\n'
        '\t\treturn config\n'
        '\t}\n',
    ),
    # Start the observer and the plugins only for a running service, after the
    # run loop's signal handler exists so helper or plugin loss always shuts
    # down gracefully.
    (
        'cmd/sing-box/cmd_run.go',
        '\t"github.com/sagernet/sing-box/adapter"\n',
        '\t"github.com/sagernet/sing-box/adapter"\n'
        '\tandroidpluginpool "github.com/sagernet/sing-box/common/androidcli/pluginpool"\n'
        '\tandroidsystemdns "github.com/sagernet/sing-box/common/androidcli/systemdns"\n',
    ),
    (
        'cmd/sing-box/cmd_run.go',
        '\tsignal.Notify(osSignals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)\n'
        '\tdefer signal.Stop(osSignals)\n'
        '\tfor {\n',
        '\tsignal.Notify(osSignals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)\n'
        '\tdefer signal.Stop(osSignals)\n'
        '\tdefer androidsystemdns.StartService(".")()\n'
        '\tdefer androidpluginpool.StartService(configPaths)()\n'
        '\tfor {\n',
    ),
    # Plugins belong to the service: stop them wherever upstream stops it.
    (
        'experimental/libbox/command_server.go',
        'func (s *CommandServer) Close() {\n',
        'func (s *CommandServer) Close() {\n'
        '\ts.closePlugins()\n',
    ),
    (
        'experimental/libbox/command_server.go',
        'func (s *CommandServer) CloseService() error {\n',
        'func (s *CommandServer) CloseService() error {\n'
        '\ts.closePlugins()\n',
    ),
)


def patch_sources(core):
    # Keep executable-path lookup upstream, but share the bridge's binary
    # UID/inode query and UDP ambiguity handling with the other Android cores.
    path = core / 'common/process/searcher_linux.go'
    text = path.read_text(encoding='utf-8')
    start = text.index('func (s *linuxSearcher) resolveSocketByNetlink(')
    end = text.index('\nfunc buildProcessPaths(', start)
    text = text[:start] + '''func (s *linuxSearcher) resolveSocketByNetlink(network string, source netip.AddrPort, destination netip.AddrPort) (inode, uid uint32, err error) {
    return resolveFlowSocket(network, source, destination)
}
''' + text[end:]
    path.write_text(text, encoding='utf-8')
    for destination_rel, old, new in PATCHES:
        path = core / destination_rel
        if not path.is_file():
            raise ValueError(f'Missing upstream file for patch: {path}')
        text = path.read_text(encoding='utf-8')
        path.write_text(replace_once(text, old, new), encoding='utf-8')
    patch_dns_packet_handlers(core)
    patch_bridge_listener(core)


def patch_bridge_listener(core):
    path = core / 'common/listener/listener_udp.go'
    text = path.read_text(encoding='utf-8')
    text = replace_once(text, 'func (l *Listener) loopUDPIn() {\n\tdefer close(l.packetOutboundClosed)', '''// WaitUDPInput waits for an already started UDP listener's input loop to exit.
func (l *Listener) WaitUDPInput() { <-l.packetOutboundClosed }

func (l *Listener) loopUDPIn() {
	defer close(l.packetOutboundClosed)
	packetSize := buf.UDPBufferSize
	if handler, ok := l.packetHandler.(interface{ PacketBufferSize() int }); ok {
		packetSize = handler.PacketBufferSize()
	}''')
    text = replace_once(text, 'l.loopUDPInBatch(batchHandler, readWaiter)', 'l.loopUDPInBatch(batchHandler, readWaiter, packetSize)')
    text = replace_once(text, '''	var buffer *buf.Buffer
	if !l.threadUnsafePacketWriter {
		buffer = buf.NewPacket()''', '''	var buffer *buf.Buffer
	if !l.threadUnsafePacketWriter {
		buffer = buf.NewSize(packetSize)''')
    text = replace_once(text, '''	} else {
		for {
			if l.threadUnsafePacketWriter {
				buffer = buf.NewPacket()
			} else {
				buffer.Reset()
			}
			n, addr, err := l.udpConn.ReadFromUDPAddrPort''', '''	} else {
		for {
			if l.threadUnsafePacketWriter {
				buffer = buf.NewSize(packetSize)
			} else {
				buffer.Reset()
			}
			n, addr, err := l.udpConn.ReadFromUDPAddrPort''')
    text = replace_once(text, '''func (l *Listener) loopUDPInBatch(handler adapter.PacketBatchHandler, readWaiter N.PacketBatchReadWaiter) {
	readWaitOptions := N.ReadWaitOptions{
		BatchSize: sBufio.DefaultPacketReadBatchSize,
	}
	readWaiter.InitializeReadWaiter(readWaitOptions)''', '''func (l *Listener) loopUDPInBatch(handler adapter.PacketBatchHandler, readWaiter N.PacketBatchReadWaiter, packetSize int) {
	readWaitOptions := N.ReadWaitOptions{BatchSize: sBufio.DefaultPacketReadBatchSize}
	if packetSize > buf.UDPBufferSize {
		readWaitOptions.MTU = packetSize
		readWaitOptions.BatchSize = max(1, readWaitOptions.BatchSize * buf.UDPBufferSize / packetSize)
	}
	readWaiter.InitializeReadWaiter(readWaitOptions)''')
    path.write_text(text, encoding='utf-8')


def replace_once(text, old, new):
    if text.count(old) != 1:
        raise ValueError(f'Upstream changed: expected exactly one {old!r}')
    return text.replace(old, new, 1)


def inject_patches(repo, core):
    # Copy each patch file to its destination in the staged checkout. The
    # destination directory must exist (it is a real upstream package);
    # refuse to create new package directories so an upstream rename is loud.
    for source_rel, destination_rel in INJECTED_FILES:
        source = repo / source_rel
        if not source.is_file():
            raise ValueError(f'Missing injected file: {source}')
        destination = core / destination_rel
        if destination.exists():
            raise ValueError(f'Upstream now owns {destination}')
        if not destination.parent.is_dir():
            raise ValueError(f'Upstream package moved, cannot inject: {destination}')
        shutil.copyfile(source, destination)


def prepare_sources(repo, core):
    # Do not change the module cache or maintain a second copy of upstream APIs.
    environment = core / 'common/androidcli'
    if environment.exists():
        raise ValueError(f'Upstream now owns {environment}')
    shutil.copytree(repo / 'environment', environment)
    shutil.copytree(repo / 'native/flowmeta', environment / 'flowmeta')
    # build_shared.py generates this package's embedded helper dex.
    shutil.copytree(repo / 'native/systemdns', environment / 'systemdns',
                    ignore=shutil.ignore_patterns('*_test.go', 'java'))
    shutil.copytree(repo / 'native/pluginpool', environment / 'pluginpool',
                    ignore=shutil.ignore_patterns('*_test.go'))
    shutil.copytree(repo / 'native/proxyip', environment / 'proxyip')
    shutil.copytree(repo / 'native/dnsevents', environment / 'dnsevents')
    inject_patches(repo, core)
    patch_sources(core)
    injected = {(core / destination_rel).resolve() for _, destination_rel in INJECTED_FILES}
    for original in core.rglob('*.go'):
        if original.name.endswith('_test.go') or original.is_relative_to(environment):
            continue
        if original.resolve() in injected:
            continue
        text = original.read_text(encoding='utf-8')
        is_command = original.parent == core / 'cmd/sing-box'
        reads_env = re.search(r'os\.(?:Getenv|LookupEnv)\(', text)
        if not is_command and not reads_env:
            continue
        if is_command:
            text = replace_once(text, 'package main', 'package androidcli')
            if original.name == 'main.go':
                text = replace_once(text, 'func main()', 'func Run()')
            if 'func init() {' in text:
                text = text.replace('func init() {', 'func init() {\n\tif !environment.IsCLI { return }')
                text = replace_once(text, 'package androidcli',
                    f'package androidcli\n\nimport environment "{ENVIRONMENT}"')
                reads_env = False
        if reads_env:
            text, count = re.subn(r'(?m)^(package \w+)\s*$',
                rf'\1\n\nimport _ "{ENVIRONMENT}"', text, count=1)
            if count != 1:
                raise ValueError(f'Cannot insert environment bootstrap: {original}')
        original.write_text(text, encoding='utf-8')


def prepare_probe_cache(repo, core, env):
    # The upstream Peek evicts expired entries. Add a read-only accessor to
    # the pinned dependency in staging so the stock cache calls remain intact.
    module = 'github.com/sagernet/sing'
    manifest = subprocess.check_output(['go', 'mod', 'download', '-json', module], cwd=core, env=env)
    source = Path(json.loads(manifest)['Dir'])
    staged = core.parent / 'sing-probe-cache'
    shutil.copytree(source, staged, copy_function=shutil.copyfile)
    package = staged / 'contrab/freelru'
    package.chmod(package.stat().st_mode | stat.S_IWUSR)
    accessor = package / 'asterisk_peek_read_only.go'
    if accessor.exists():
        raise ValueError(f'Upstream now owns {accessor}')
    shutil.copyfile(repo / 'patches/freelru/peek_read_only.go', accessor)
    shutil.copyfile(repo / 'patches/freelru/refresh_live.go', package / 'asterisk_refresh_live.go')
    prepare_bridge_udp_nat(repo, staged, core)
    patch_udp_io(staged)
    subprocess.run(['go', 'mod', 'edit', f'-replace={module}={staged.resolve()}'],
                   cwd=core, env=env, check=True)


def prepare_bridge_udp_nat(repo, staged, core):
    # Keep bridge queue and lifetime semantics local to the authenticated inbound.
    package = core / 'common/androidcli/udpnat'
    shutil.copytree(staged / 'common/udpnat2', package, copy_function=shutil.copyfile)
    package.chmod(package.stat().st_mode | stat.S_IWUSR)
    shutil.copyfile(repo / 'patches/udpnat2/packets.go', package / 'packets.go')
    service = package / 'service.go'
    text = service.read_text(encoding='utf-8')
    for unused in ('net/netip', 'github.com/sagernet/sing/common/buf', 'github.com/sagernet/sing/common/pipe'):
        text = replace_once(text, f'\n\t"{unused}"', '')
    text = replace_once(text, '\n\tM "github.com/sagernet/sing/common/metadata"', '')
    text = text.replace('netip.AddrPort', 'FlowKey')
    text = replace_once(text, 'type Service struct {', 'type Service struct {\n\texpiryChanged func()')
    text = replace_once(text, 'type PrepareFunc func(source M.Socksaddr, destination M.Socksaddr, userData any)',
                        'type PrepareFunc func(FlowKey)')
    begin = text.index('func (s *Service) NewPacket(')
    end = text.index('func (s *Service) Purge()', begin)
    service.write_text(text[:begin] + text[end:], encoding='utf-8')

    conn = package / 'conn.go'
    text = conn.read_text(encoding='utf-8')
    text = replace_once(text, '\n\t"net/netip"', '')
    text = replace_once(text, 'cache           *freelru.Cache[netip.AddrPort, *natConn]',
                        'cache           *freelru.Cache[FlowKey, *natConn]\n\tkey             FlowKey\n\texpiryChanged   func()')
    text = replace_once(text, 'w.conn.cache.GetAndRefresh(w.conn.localAddr.AddrPort())', 'w.conn.refresh()')
    text = replace_once(text, 'c.cache.GetAndRefresh(c.localAddr.AddrPort())', 'c.refresh()')
    text = replace_once(text, 'c.cache.PeekWithLifetime(c.localAddr.AddrPort())', 'c.cache.PeekWithLifetime(c.key)')
    text = replace_once(text, '\treturn c.cache.UpdateLifetime(c.localAddr.AddrPort(), c, timeout)', '''	if !c.cache.UpdateLifetime(c.key, c, timeout) {
		return false
	}
	if c.expiryChanged != nil {
		c.expiryChanged()
	}
	return true''')
    begin = text.index('func (c *natConn) ReadPacket(')
    end = text.index('func (c *natConn) WritePacket(', begin)
    text = text[:begin] + '''func (c *natConn) ReadPacket(buffer *buf.Buffer) (M.Socksaddr, error) {
	packet, err := c.nextPacket(true)
	if err != nil {
		return M.Socksaddr{}, err
	}
	_, err = buffer.ReadOnceFrom(packet.Buffer)
	destination := packet.Destination
	releasePacket(packet)
	return destination, err
}

''' + text[end:]
    begin = text.index('func (c *natConn) WaitReadPacket(')
    end = text.index('func (c *natConn) Timeout(', begin)
    text = text[:begin] + (repo / 'patches/udpnat2/queue.go.inc').read_text(encoding='utf-8') + '\n' + text[end:]
    text = replace_once(text, '''		close(c.doneChan)
		common.Close(c.handler)''', '''		c.handlerAccess.Lock()
		close(c.doneChan)
		for len(c.packetChan) != 0 {
			select {
			case packet := <-c.packetChan:
				releasePacket(packet)
			default:
			}
		}
		handler := c.handler
		c.handler = nil
		c.handlerAccess.Unlock()
		common.Close(handler)''')
    conn.write_text(text, encoding='utf-8')

    conn_test = package / 'conn_test.go'
    text = conn_test.read_text(encoding='utf-8')
    text = replace_once(text, '\n\t"net/netip"', '')
    text = replace_once(text, 'freelru.New[netip.AddrPort, *natConn](1, maphash.NewHasher[netip.AddrPort]()',
                        'freelru.New[FlowKey, *natConn](1, maphash.NewHasher[FlowKey]()')
    conn_test.write_text(text, encoding='utf-8')


def patch_udp_io(staged):
    sockaddr = staged / 'common/metadata/addr_linux.go'
    text = sockaddr.read_text(encoding='utf-8')
    text = replace_once(text, '"encoding/binary"', '"encoding/binary"\n\t"net"\n\t"strconv"')
    text = replace_once(text, '''		sa.Addr = addrPort.Addr().As16()
''', '''		sa.Addr = addrPort.Addr().As16()
		if zone := addrPort.Addr().Zone(); zone != "" {
			if index, err := strconv.ParseUint(zone, 10, 32); err == nil {
				sa.Scope_id = uint32(index)
			} else if iface, err := net.InterfaceByName(zone); err == nil {
				sa.Scope_id = uint32(iface.Index)
			}
		}
''')
    sockaddr.write_text(text, encoding='utf-8')

    sockaddr = staged / 'common/metadata/addr_unix.go'
    text = sockaddr.read_text(encoding='utf-8')
    text = replace_once(text, '"net/netip"', '"net"\n\t"net/netip"\n\t"strconv"')
    text = replace_once(text, 'func AddrPortFromSockaddr(', '''func ipv6AddressWithScope(addr [16]byte, index uint32) netip.Addr {
	ip := netip.AddrFrom16(addr)
	if index == 0 {
		return ip
	}
	if iface, err := net.InterfaceByIndex(int(index)); err == nil {
		return ip.WithZone(iface.Name)
	}
	return ip.WithZone(strconv.FormatUint(uint64(index), 10))
}

func AddrPortFromSockaddr(''')
    text = replace_once(text, 'netip.AddrFrom16(addr.Addr), uint16(addr.Port)',
                        'ipv6AddressWithScope(addr.Addr, addr.ZoneId), uint16(addr.Port)')
    text = replace_once(text, 'netip.AddrFrom16(sa6.Addr), port',
                        'ipv6AddressWithScope(sa6.Addr, sa6.Scope_id), port')
    sockaddr.write_text(text, encoding='utf-8')

    reader = staged / 'common/bufio/copy_direct_posix.go'
    text = reader.read_text(encoding='utf-8')
    text = replace_once(text, '\n\t"net/netip"', '')
    text = replace_once(text, '''		switch fromAddr := from.(type) {
		case *unix.SockaddrInet4:
			w.readFrom = M.SocksaddrFrom(netip.AddrFrom4(fromAddr.Addr), uint16(fromAddr.Port))
		case *unix.SockaddrInet6:
			w.readFrom = M.SocksaddrFrom(netip.AddrFrom16(fromAddr.Addr), uint16(fromAddr.Port)).Unwrap()
		}''', '\t\tw.readFrom = M.SocksaddrFromNetIP(M.AddrPortFromSockaddr(from)).Unwrap()')
    reader.write_text(text, encoding='utf-8')

    # A connected UDP socket uses the stream read waiter. Let an authenticated
    # bridge opt into its full configured MTU when the stream default is smaller.
    bind = staged / 'common/bufio/bind.go'
    text = bind.read_text(encoding='utf-8')
    text = replace_once(text, 'type UnbindPacketConn struct {\n\tN.ExtendedConn', (
        'type UnbindPacketConn struct {\n\tN.ExtendedConn\n\tincreaseReadBuffer bool'))
    text = replace_once(text, '''	return &UnbindPacketConn{
		NewExtendedConn(conn),
		M.SocksaddrFromNet(conn.RemoteAddr()),
	}''', '''	return NewUnbindPacketConnWithReadBuffer(conn, false)
}

func NewUnbindPacketConnWithReadBuffer(conn net.Conn, increase bool) N.NetPacketConn {
	return &UnbindPacketConn{
		ExtendedConn: NewExtendedConn(conn),
		increaseReadBuffer: increase,
		addr: M.SocksaddrFromNet(conn.RemoteAddr()),
	}''')
    text = replace_once(text, '''	return &UnbindPacketConn{
		NewExtendedConn(conn),
		addr,
	}''', '''	return &UnbindPacketConn{ExtendedConn: NewExtendedConn(conn), addr: addr}''')
    text = replace_once(text, '&unbindPacketReadWaiter{readWaiter, c.addr}', (
        '&unbindPacketReadWaiter{readWaiter, c.addr, c.increaseReadBuffer}'))
    bind.write_text(text, encoding='utf-8')

    waiter = staged / 'common/bufio/bind_wait.go'
    text = waiter.read_text(encoding='utf-8')
    text = replace_once(text, 'type unbindPacketReadWaiter struct {\n\treadWaiter N.ReadWaiter\n\taddr       M.Socksaddr',
                        'type unbindPacketReadWaiter struct {\n\treadWaiter N.ReadWaiter\n\taddr M.Socksaddr\n\tincreaseReadBuffer bool')
    text = replace_once(text, 'func (w *unbindPacketReadWaiter) InitializeReadWaiter(options N.ReadWaitOptions) (needCopy bool) {',
                        '''func (w *unbindPacketReadWaiter) InitializeReadWaiter(options N.ReadWaitOptions) (needCopy bool) {
	if w.increaseReadBuffer {
		options.IncreaseBuffer = true
	}''')
    waiter.write_text(text, encoding='utf-8')
