package systemdns

import (
	"testing"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
)

func localServer(tag string) option.DNSServerOptions {
	return option.DNSServerOptions{Type: C.DNSTypeLocal, Tag: tag}
}

func remoteServer(tag string) option.DNSServerOptions {
	options := &option.RemoteTLSDNSServerOptions{}
	options.Server = "192.0.2.1"
	return option.DNSServerOptions{Type: C.DNSTypeTLS, Tag: tag, Options: options}
}

func domainServer(tag, resolver string) option.DNSServerOptions {
	options := &option.RemoteTLSDNSServerOptions{}
	options.Server = "resolver.example.com"
	options.DomainResolver = &option.DomainResolveOptions{Server: resolver}
	return option.DNSServerOptions{Type: C.DNSTypeTLS, Tag: tag, Options: options}
}

func groupServer(tag string, members ...string) option.DNSServerOptions {
	return option.DNSServerOptions{
		Type:    "group",
		Tag:     tag,
		Options: &option.GroupDNSServerOptions{Servers: members},
	}
}

func dnsOptions(servers []option.DNSServerOptions, final string) *option.DNSOptions {
	return &option.DNSOptions{
		RawDNSOptions: option.RawDNSOptions{Servers: servers, Final: final},
	}
}

func TestUsesLocalDNS(t *testing.T) {
	outbound := &option.SOCKSOutboundOptions{}
	outbound.Server = "proxy.example.com"
	outbound.DomainResolver = &option.DomainResolveOptions{Server: "remote"}
	for _, testCase := range []struct {
		name    string
		options option.Options
		want    bool
	}{
		{
			name:    "no dns section falls back to implicit local",
			options: option.Options{},
			want:    true,
		},
		{
			name:    "no servers falls back to implicit local",
			options: option.Options{DNS: dnsOptions(nil, "proxy")},
			want:    true,
		},
		{
			name: "empty final uses first remote IP server",
			options: option.Options{DNS: dnsOptions(
				[]option.DNSServerOptions{remoteServer("proxy")}, "",
			)},
			want: false,
		},
		{
			name: "empty final uses first untagged local server",
			options: option.Options{DNS: dnsOptions(
				[]option.DNSServerOptions{localServer(""), remoteServer("")}, "",
			)},
			want: true,
		},
		{
			name: "unused server and its local resolver do not count",
			options: option.Options{DNS: dnsOptions(
				[]option.DNSServerOptions{remoteServer(""), domainServer("unused", "sys"), localServer("sys")}, "",
			)},
			want: false,
		},
		{
			name: "remote domain uses local resolver",
			options: option.Options{
				DNS: dnsOptions([]option.DNSServerOptions{localServer("sys"), domainServer("remote", "sys")}, "remote"),
				Route: &option.RouteOptions{
					DefaultDomainResolver: &option.DomainResolveOptions{Server: "remote"},
				},
			},
			want: true,
		},
		{
			name: "group reaches local through remote domain",
			options: option.Options{DNS: dnsOptions(
				[]option.DNSServerOptions{groupServer("pool", "remote"), domainServer("remote", "sys"), localServer("sys")}, "pool",
			)},
			want: true,
		},
		{
			name: "remote resolver follows numeric tag of untagged server",
			options: option.Options{DNS: dnsOptions(
				[]option.DNSServerOptions{domainServer("remote", "1"), localServer("")}, "remote",
			)},
			want: true,
		},
		{
			name: "resolver cycle does not reach unused local",
			options: option.Options{DNS: dnsOptions(
				[]option.DNSServerOptions{domainServer("a", "b"), domainServer("b", "a"), localServer("sys")}, "a",
			)},
			want: false,
		},
		{
			name: "resolver cycle does not hide another group member",
			options: option.Options{DNS: dnsOptions(
				[]option.DNSServerOptions{domainServer("a", "pool"), groupServer("pool", "a", "sys"), localServer("sys")}, "a",
			)},
			want: true,
		},
		{
			name: "final uses local server",
			options: option.Options{DNS: dnsOptions(
				[]option.DNSServerOptions{localServer("direct"), remoteServer("proxy")}, "direct",
			)},
			want: true,
		},
		{
			name: "route default domain resolver uses local server",
			options: option.Options{
				DNS: dnsOptions(
					[]option.DNSServerOptions{localServer("direct"), remoteServer("proxy")}, "proxy",
				),
				Route: &option.RouteOptions{
					DefaultDomainResolver: &option.DomainResolveOptions{Server: "direct"},
				},
			},
			want: true,
		},
		{
			name: "group final reaches local server",
			options: option.Options{DNS: dnsOptions(
				[]option.DNSServerOptions{
					localServer("direct"),
					groupServer("mixed", "proxy", "direct"),
					remoteServer("proxy"),
				},
				"mixed",
			)},
			want: true,
		},
		{
			name: "dns rule routes to local server",
			options: option.Options{DNS: &option.DNSOptions{
				RawDNSOptions: option.RawDNSOptions{
					Servers: []option.DNSServerOptions{localServer("direct"), remoteServer("proxy")},
					Final:   "proxy",
					Rules: []option.DNSRule{{
						Type: C.RuleTypeDefault,
						DefaultOptions: option.DefaultDNSRule{
							DNSRuleAction: option.DNSRuleAction{
								Action: C.RuleActionTypeRoute,
								RouteOptions: option.DNSRouteActionOptions{
									Server: "direct",
								},
							},
						},
					}},
				},
			}},
			want: true,
		},
		{
			name: "route rule resolves through local server",
			options: option.Options{
				DNS: dnsOptions(
					[]option.DNSServerOptions{localServer("direct"), remoteServer("proxy")}, "proxy",
				),
				Route: &option.RouteOptions{
					Rules: []option.Rule{{
						Type: C.RuleTypeDefault,
						DefaultOptions: option.DefaultRule{
							RuleAction: option.RuleAction{
								Action:         C.RuleActionTypeResolve,
								ResolveOptions: option.RouteActionResolve{Server: "direct"},
							},
						},
					}},
				},
			},
			want: true,
		},
		{
			name: "outbound dialer reaches local through non-default remote server",
			options: option.Options{
				DNS: dnsOptions([]option.DNSServerOptions{
					remoteServer("ip"), domainServer("remote", "sys"), localServer("sys"),
				}, ""),
				Outbounds: []option.Outbound{{Type: C.TypeSOCKS, Options: outbound}},
			},
			want: true,
		},
		{
			name: "SOCKS4 inner resolver uses local server",
			options: option.Options{
				DNS: dnsOptions(
					[]option.DNSServerOptions{localServer("direct"), remoteServer("proxy")}, "proxy",
				),
				Outbounds: []option.Outbound{{
					Type: "socks",
					Tag:  "out",
					Options: &option.SOCKSOutboundOptions{
						Version:             "4",
						InnerDomainResolver: &option.DomainResolveOptions{Server: "direct"},
					},
				}},
			},
			want: true,
		},
		{
			name: "SOCKS5 ignores SOCKS4-only inner resolver",
			options: option.Options{
				DNS: dnsOptions([]option.DNSServerOptions{remoteServer("ip"), localServer("sys")}, "ip"),
				Outbounds: []option.Outbound{{
					Type: C.TypeSOCKS,
					Options: &option.SOCKSOutboundOptions{
						Version:             "5",
						InnerDomainResolver: &option.DomainResolveOptions{Server: "sys"},
					},
				}},
			},
			want: false,
		},
		{
			name: "typed nil options do not reference a resolver",
			options: option.Options{
				DNS: dnsOptions([]option.DNSServerOptions{
					{Type: C.DNSTypeTLS, Tag: "remote", Options: (*option.RemoteTLSDNSServerOptions)(nil)},
				}, "remote"),
				Outbounds: []option.Outbound{{Type: C.TypeSOCKS, Options: (*option.SOCKSOutboundOptions)(nil)}},
			},
			want: false,
		},
		{
			name: "all references remote",
			options: option.Options{
				DNS: dnsOptions(
					[]option.DNSServerOptions{localServer("direct"), remoteServer("proxy")}, "proxy",
				),
				Route: &option.RouteOptions{
					DefaultDomainResolver: &option.DomainResolveOptions{Server: "proxy"},
				},
			},
			want: false,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := UsesLocalDNS(testCase.options); got != testCase.want {
				t.Fatalf("UsesLocalDNS() = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestIndirectResolverOptions(t *testing.T) {
	// An omitted final selects the remote IP server; the only reference to the
	// local server is through a different transport's explicit resolver.
	ref := &option.DomainResolveOptions{Server: "remote"}
	dialer := option.DialerOptions{}
	dialer.DomainResolver = ref
	client := &option.HTTPClientOptions{DialerOptions: dialer}
	ntp := &option.NTPOptions{Enabled: true, DialerOptions: dialer}
	ntp.Server = "time.example.com"
	for _, test := range []struct {
		name    string
		options option.Options
		want    bool
	}{
		{"enabled NTP", option.Options{NTP: ntp}, true},
		{"disabled NTP", option.Options{NTP: &option.NTPOptions{DialerOptions: dialer}}, false},
		{"inbound STUN", option.Options{Inbounds: []option.Inbound{{Options: &option.Hysteria2InboundOptions{
			Realm: &option.Hysteria2InboundRealm{STUNDomainResolver: ref},
		}}}}, true},
		{"outbound inline HTTP client", option.Options{Outbounds: []option.Outbound{{Options: &option.Hysteria2OutboundOptions{
			Realm: &option.Hysteria2Realm{HTTPClient: client},
		}}}}, true},
		{"rule set client", option.Options{Route: &option.RouteOptions{RuleSet: []option.RuleSet{{
			Type: C.RuleSetTypeRemote, RemoteOptions: option.RemoteRuleSet{HTTPClient: client},
		}}}}, true},
		{"provider override", option.Options{Providers: []option.Provider{{Options: &option.ProviderRemoteOptions{
			OverrideDialer: &option.OverrideDialerOptions{DomainResolver: ref},
		}}}}, true},
		{"inline provider", option.Options{Providers: []option.Provider{{Options: &option.ProviderInlineOptions{
			Outbounds: []option.Outbound{{Options: &option.SOCKSOutboundOptions{DialerOptions: dialer}}},
		}}}}, true},
		{"endpoint subdialer", option.Options{Endpoints: []option.Endpoint{{Options: &option.TailscaleEndpointOptions{
			DERPDialer: &dialer,
		}}}}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.options.DNS = dnsOptions([]option.DNSServerOptions{
				remoteServer("ip"), domainServer("remote", "sys"), localServer("sys"),
			}, "")
			if got := UsesLocalDNS(test.options); got != test.want {
				t.Fatalf("UsesLocalDNS() = %v, want %v", got, test.want)
			}
		})
	}
}
