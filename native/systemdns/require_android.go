//go:build android

package systemdns

import (
	environment "github.com/sagernet/sing-box/common/androidcli"
	"github.com/sagernet/sing-box/option"
)

// RequiresSystemDNS is true only for a standalone ROOT CLI whose configuration
// can resolve through the local DNS transport. The observer is not needed when
// every query goes to an explicitly configured remote server.
func RequiresSystemDNS(options option.Options) bool {
	return environment.ManagedSystemDNS() && UsesLocalDNS(options)
}
