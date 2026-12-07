package systemdns

import (
	"reflect"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
)

// UsesLocalDNS reports whether a configuration can resolve names through the
// local (system) DNS transport. The ROOT observer is only needed then: it
// supplies the Android network's DNS servers to that transport.
//
// When dns.servers is empty or dns.final is empty, sing-box creates an implicit
// local transport as the default resolver, so those configurations need it too.
// A declared local server that nothing references is never queried, so it does
// not count on its own.
func UsesLocalDNS(options option.Options) bool {
	if options.DNS == nil || len(options.DNS.Servers) == 0 {
		return true
	}
	if options.DNS.Final == "" {
		return true
	}
	serverByTag := make(map[string]option.DNSServerOptions, len(options.DNS.Servers))
	for _, server := range options.DNS.Servers {
		serverByTag[server.Tag] = server
	}
	usesServer := func(tag string) bool {
		return serverUsesLocalDNS(serverByTag, tag, make(map[string]bool))
	}
	if usesServer(options.DNS.Final) {
		return true
	}
	if options.Route != nil {
		if resolver := options.Route.DefaultDomainResolver; resolver != nil && usesServer(resolver.Server) {
			return true
		}
		for _, rule := range options.Route.Rules {
			if routeRuleUsesServer(rule, usesServer) {
				return true
			}
		}
	}
	for _, rule := range options.DNS.Rules {
		if dnsRuleUsesServer(rule, usesServer) {
			return true
		}
	}
	for _, outbound := range options.Outbounds {
		if optionsReferenceResolver(outbound.Options, usesServer) {
			return true
		}
	}
	for _, endpoint := range options.Endpoints {
		if optionsReferenceResolver(endpoint.Options, usesServer) {
			return true
		}
	}
	for _, inbound := range options.Inbounds {
		if optionsReferenceResolver(inbound.Options, usesServer) {
			return true
		}
	}
	for _, client := range options.HTTPClients {
		if optionsReferenceResolver(client, usesServer) {
			return true
		}
	}
	for _, provider := range options.Providers {
		if optionsReferenceResolver(provider.Options, usesServer) {
			return true
		}
	}
	for _, service := range options.Services {
		if optionsReferenceResolver(service.Options, usesServer) {
			return true
		}
	}
	return false
}

func serverUsesLocalDNS(serverByTag map[string]option.DNSServerOptions, tag string, seen map[string]bool) bool {
	if tag == "" || seen[tag] {
		return false
	}
	seen[tag] = true
	server, declared := serverByTag[tag]
	if !declared {
		// The implicit default transport is registered under the "local" tag.
		return tag == C.DNSTypeLocal
	}
	if server.Type == C.DNSTypeLocal {
		return true
	}
	var groupServers []string
	switch group := server.Options.(type) {
	case option.GroupDNSServerOptions:
		groupServers = group.Servers
	case *option.GroupDNSServerOptions:
		groupServers = group.Servers
	case nil:
		return false
	}
	for _, child := range groupServers {
		if serverUsesLocalDNS(serverByTag, child, seen) {
			return true
		}
	}
	return false
}

func dnsRuleUsesServer(rule option.DNSRule, usesServer func(string) bool) bool {
	switch rule.Type {
	case C.RuleTypeLogical:
		if usesServer(rule.LogicalOptions.RouteOptions.Server) ||
			usesServer(rule.LogicalOptions.EvaluateOptions.Server) {
			return true
		}
		for _, child := range rule.LogicalOptions.Rules {
			if dnsRuleUsesServer(child, usesServer) {
				return true
			}
		}
		return false
	default:
		return usesServer(rule.DefaultOptions.RouteOptions.Server) ||
			usesServer(rule.DefaultOptions.EvaluateOptions.Server)
	}
}

func routeRuleUsesServer(rule option.Rule, usesServer func(string) bool) bool {
	switch rule.Type {
	case C.RuleTypeLogical:
		if usesServer(rule.LogicalOptions.ResolveOptions.Server) {
			return true
		}
		for _, child := range rule.LogicalOptions.Rules {
			if routeRuleUsesServer(child, usesServer) {
				return true
			}
		}
		return false
	default:
		return usesServer(rule.DefaultOptions.ResolveOptions.Server)
	}
}

var domainResolveOptionsType = reflect.TypeOf(option.DomainResolveOptions{})

// optionsReferenceResolver looks for a domain_resolver-style field in an
// option tree (outbound, endpoint, inbound, HTTP client, provider, service).
func optionsReferenceResolver(options any, usesServer func(string) bool) bool {
	if options == nil {
		return false
	}
	return walkResolverOptions(reflect.ValueOf(options), 0, usesServer)
}

func walkResolverOptions(value reflect.Value, depth int, usesServer func(string) bool) bool {
	if depth > 4 || !value.IsValid() {
		return false
	}
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		if value.IsNil() {
			return false
		}
		return walkResolverOptions(value.Elem(), depth+1, usesServer)
	case reflect.Struct:
		if value.Type() == domainResolveOptionsType {
			server := value.FieldByName("Server")
			return server.IsValid() && server.Kind() == reflect.String &&
				usesServer(server.String())
		}
		for i := 0; i < value.NumField(); i++ {
			if walkResolverOptions(value.Field(i), depth+1, usesServer) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < value.Len(); i++ {
			if walkResolverOptions(value.Index(i), depth+1, usesServer) {
				return true
			}
		}
	}
	return false
}
