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
	return option.DNSServerOptions{Type: "tls", Tag: tag}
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
			name: "empty final uses implicit local default",
			options: option.Options{DNS: dnsOptions(
				[]option.DNSServerOptions{remoteServer("proxy")}, "",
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
								Action:        C.RuleActionTypeResolve,
								ResolveOptions: option.RouteActionResolve{Server: "direct"},
							},
						},
					}},
				},
			},
			want: true,
		},
		{
			name: "outbound domain resolver uses local server",
			options: option.Options{
				DNS: dnsOptions(
					[]option.DNSServerOptions{localServer("direct"), remoteServer("proxy")}, "proxy",
				),
				Outbounds: []option.Outbound{{
					Type: "socks",
					Tag:  "out",
					Options: &option.SOCKSOutboundOptions{
						InnerDomainResolver: &option.DomainResolveOptions{Server: "direct"},
					},
				}},
			},
			want: true,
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
