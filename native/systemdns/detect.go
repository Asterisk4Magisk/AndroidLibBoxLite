package systemdns

import (
	"reflect"
	"strconv"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
)

// UsesLocalDNS reports whether a configuration can resolve names through the
// local (system) DNS transport. The ROOT observer is only needed then: it
// supplies the Android network's DNS servers to that transport.
//
// Without configured servers the default is an implicit local transport.
// Otherwise an empty dns.final selects the first server. Only follow groups
// and resolver dependencies from referenced servers, not unused declarations.
func UsesLocalDNS(options option.Options) bool {
	if options.DNS == nil || len(options.DNS.Servers) == 0 {
		return true
	}
	final := options.DNS.Final
	serverByTag := make(map[string]option.DNSServerOptions, len(options.DNS.Servers))
	for i, server := range options.DNS.Servers {
		tag := server.Tag
		if tag == "" {
			tag = strconv.Itoa(i) // Match the tag assigned by box.New.
		}
		if i == 0 && final == "" {
			final = tag
		}
		serverByTag[tag] = server
	}
	seen := make(map[string]bool, len(serverByTag))
	usesServer := func(tag string) bool {
		return serverUsesLocalDNS(serverByTag, tag, seen)
	}
	if usesServer(final) {
		return true
	}
	if ntp := options.NTP; ntp != nil && ntp.Enabled && ntp.DomainResolver != nil && usesServer(ntp.DomainResolver.Server) {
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
		for _, set := range options.Route.RuleSet {
			if set.Type == C.RuleSetTypeRemote && optionsReferenceResolver(set.RemoteOptions.HTTPClient, usesServer) {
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
		return false
	}
	if server.Type == C.DNSTypeLocal {
		return true
	}
	var groupServers []string
	switch options := server.Options.(type) {
	case option.GroupDNSServerOptions:
		groupServers = options.Servers
	case *option.GroupDNSServerOptions:
		if options != nil {
			groupServers = options.Servers
		}
	case option.DialerOptionsWrapper:
		// The remote DNS transports embed a dialer at different depths. Its
		// resolver is the transport dependency, even through another group.
		if value := reflect.ValueOf(options); value.Kind() == reflect.Pointer && value.IsNil() {
			return false
		}
		resolver := options.TakeDialerOptions().DomainResolver
		return resolver != nil && serverUsesLocalDNS(serverByTag, resolver.Server, seen)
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

// Option trees can contain several independent dialers, inline HTTP clients
// and even provider-supplied outbounds. A top-level dialer isn't the whole tree.
func optionsReferenceResolver(options any, usesServer func(string) bool) bool {
	return walkResolverOptions(reflect.ValueOf(options), 0, usesServer)
}

func walkResolverOptions(value reflect.Value, depth int, usesServer func(string) bool) bool {
	// Bound recursion for programmatically constructed options, including cycles.
	if depth > 16 || !value.IsValid() || !value.CanInterface() {
		return false
	}
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		if value.IsNil() {
			return false
		}
		return walkResolverOptions(value.Elem(), depth+1, usesServer)
	case reflect.Struct:
		if value.Type() == reflect.TypeFor[option.DomainResolveOptions]() {
			return usesServer(value.Interface().(option.DomainResolveOptions).Server)
		}
		if value.Type() == reflect.TypeFor[option.DialerOptions]() {
			resolver := value.Interface().(option.DialerOptions).DomainResolver
			return resolver != nil && usesServer(resolver.Server)
		}
		for i := 0; i < value.NumField(); i++ {
			field := value.Field(i)
			if field.Type() == reflect.TypeFor[*option.DomainResolveOptions]() && value.CanAddr() &&
				value.Type().Field(i).Name == "InnerDomainResolver" {
				// Some protocols only use their inner resolver in specific modes.
				if inner, ok := value.Addr().Interface().(option.InnerDomainResolverOptionsWrapper); ok {
					field = reflect.ValueOf(inner.TakeInnerDomainResolverOptions())
				}
			}
			if walkResolverOptions(field, depth+1, usesServer) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		switch value.Type().Elem().Kind() {
		case reflect.String, reflect.Uint8:
			return false
		}
		for i := 0; i < value.Len(); i++ {
			if walkResolverOptions(value.Index(i), depth+1, usesServer) {
				return true
			}
		}
	}
	return false
}
