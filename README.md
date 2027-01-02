# AndroidLibBoxLite

Android `libbox.aar` built from [reF1nd/sing-box](https://github.com/reF1nd/sing-box), with upstream sing-ffi Kotlin bindings and a CLI sharing one Go native library.

## Contents

Each Android ABI (`armeabi-v7a`, `arm64-v8a`, `x86`, `x86_64`) contains:

- `libbox.so`: sing-box, the Go runtime, JNI bindings, and the CLI entry point.
- `libsing-box.so`: a small executable launcher that loads the sibling `libbox.so`.

The package remains `io.nekohasekai.libbox`. The build uses the core's `experimental/libbox/ffi.json` and the version of sing-ffi pinned by that core. `libbox-sources.jar` contains the exact `Libbox.kt` compiled into the AAR.

## Build

Install Go (version in `go.mod`), Python 3.10+, JDK 21+, the Kotlin compiler distribution (CI uses 2.4.10), Android SDK (platform 37.0 and Build Tools 37.0.0), and NDK. Set `ANDROID_HOME`, `ANDROID_NDK_HOME`, `JAVA_HOME` and `KOTLIN_HOME`. Put `java` and `kotlinc` on `PATH`. The compiler distribution must include `lib/kotlinx-coroutines-core-jvm.jar`.

```sh
python3 scripts/build_shared.py
# Optional: build one ABI and retain intermediate files and logs.
python3 scripts/build_shared.py --arch arm64 --work-dir work --output libbox.aar
```

On Windows, use `python` instead of `python3`. Build tags are maintained locally in `build_tags.txt`. Core updates do not change this list. sing-ffi uses the linker flags in the pinned upstream `experimental/libbox/ffi.json` with `VERSION` set to the core version. JNI and CLI use the same tag set. The minimum Android API is 26. Sources are copied to a temporary workspace, preserving upstream dependency replacements. The checkout and Go module cache are not patched. No Gradle project is needed.

Both JNI and CLI include QUIC, DHCP DNS, WireGuard, uTLS, Tailscale, OpenVPN, OpenConnect, Naive outbound, and eBPF. The 11 `ts_omit_*` tags exclude features such as Tailscale SSH, Taildrop, and Drive. The separate SSH outbound remains available.

The build omits gVisor, ACME, Clash HTTP API, CCM, OCM, Cloudflare Tunnel, USB/IP, IKEv2, SSTP, and NetBird (`with_netbird`). The upstream Command API and API service remain available.

## CLI

Execute `libsing-box.so` directly from the application's native library directory, preserving upstream arguments:

```sh
/path/to/nativeLibraryDir/libsing-box.so version
/path/to/nativeLibraryDir/libsing-box.so run -D /path/to/work -c config.json
```

The launcher resolves its sibling through `/proc/self/exe`. It does not need copying into the working directory. `ANDROID_BOX_LIBRARY` optionally specifies an absolute path to `libbox.so`. The exported ABI is `AndroidBoxCLI_v1` and is for standalone processes only. JNI callers use the generated Kotlin API. Native extraction must be enabled by the consuming app so both files exist on disk.

CLI and JNI share the native file, not a running process. The launcher imports the native environment and restores standard output/error before running the upstream command. `GOGC`, `GOMEMLIMIT`, and `GOMAXPROCS` are restored explicitly for the shared Go runtime. Custom standalone CLI support remains the consuming application's responsibility.

For supervised ROOT `run`, `ASTERISK_POWER_FD` can identify an inherited private stream.
Byte `1` skips periodic URL test, load-balancing and provider health checks and defers
scheduled provider and rule-set refreshes. Byte `0` or a disconnected stream restores
normal scheduling. Missed probes are skipped. A pending automatic refresh can
still run after a manual refresh during sleep.
Startup, manual actions, failure recovery, proxy traffic and protocol timers remain
available. JNI and standalone runs without the descriptor use normal scheduling.

## Local Command API

The Command API also provides `daemon.DnsEventsService`. Android callers
use `CommandClient.getDnsEventsVersion(token)` to check for version `1`
(`0` indicates an older core) and `subscribeDnsEvents(token, handler)` to
receive one JSON event per callback. Use `subscribeDnsEventBatches(token, handler)`
to receive NDJSON batches through the same callback. The client requests
`x-asterisk-dns-events-format: ndjson` and the server echoes the header
when batching is available. Cores with the original DNS API send one live
event per callback.
The current core replays up to 1,000 recent events in either stream, oldest first,
then sends live events. A batch stream sends its last history batch immediately
and batches live events for up to 100 ms. When collection ends, call
`session.goClose()` and release the handle with `session.close()`.
The calls use the usual API credentials and the 64-digit hex
`x-asterisk-probe-token` from `proxy-ip-probe.token` in the command server's
base directory or the standalone core's working directory. Events include the
question, result and elapsed time, with source, upstream, route and UID when
available. When `route.find_process` is enabled, events reuse connection
ownership and report `uidSource: socket` when a UID is available.
Delivery is best effort and events can be dropped under load.
An event’s answer list is limited to 64 records or 8 KiB of uncompressed DNS record data.

## ROOT system DNS integration

Android has no `/etc/resolv.conf`, so upstream's `local` DNS server falls back to `127.0.0.1:53`. A running standalone CLI (`run`) with effective UID 0 therefore starts its own Java network observer; JNI and other CLI commands (`version`, `check`, `format`, ...) do not. The observer uses ConnectivityManager / LinkProperties to supply physical-network DNS addresses, and the `local` transport queries them from the core's own sockets. Android's resolver is never asked to perform the lookup, so ROOT routing that exempts the core by owner also covers these queries.

The observer is only needed when a query can reach the local DNS transport: an empty `dns.servers` list, an empty `dns.final`, or a `local` server referenced through DNS/route rules, groups or dialer resolvers still starts it; an unreferenced `local` server does not. When the standalone ROOT supervisor provides its native observer, the core subscribes to it through the inherited `ASTERISK_SYSTEM_DNS_FD` Unix stream instead of starting the Java helper, and falls back to the helper when the channel is absent, unsupported or fails. The supervisor restricts the native path to the verified Android 17 Connectivity layout and starts no observer until the core subscribes.

The build compiles `native/systemdns/java` with javac and SDK D8, then embeds the single dex in `libbox.so`. At startup the core verifies and reuses `<working-directory>/system-dns-helper.dex`, or atomically replaces it from the embedded bytes. The file is root-owned, mode 0400, and retained at exit with any ART cache.

An anonymous socketpair carries version 1 address snapshots directly to the core as fd 0 and fd 3; no named socket is created. Helper failure, including loss of the connectivity service when system_server restarts, clears DNS and shuts the core down gracefully with status 70. JNI continues to use the platform's `LocalDNSTransport`.

Host tests: `go test ./native/systemdns` (file-cache tests need Linux or Android). AVD regression: `tools/test_root_system_dns_core.py`.

## Protocol plugins

Protocols that ship as separate plugin APKs (Mieru, ShadowQUIC, ...) run as supervised child processes of the core and speak SOCKS to it over loopback. The app decides what runs; the core only supervises the processes an envelope describes. The envelope keeps the field names of Husi's plugin pool (`workingDir`, `protectPath`, `verifyPeer`, `plugins[].name/command/environment/files`), so its plugin packages work unchanged.

- JNI: `CommandServer.startOrReloadServiceWithPlugins(config, overrides, envelope)`. An empty envelope behaves like `startOrReloadService`. A reload restarts only plugins whose spec changed. Both `closeService()` and `goClose()` stop them.
- CLI `run`: reads `plugin.json` beside the first `-c` config that has one. The working directory is not searched. A plugin that cannot start or keep running shuts the core down gracefully with status 70.
- `files` are written mode 0600 into `workingDir` and removed when the plugin stops; `${file:name}` in `command` or `environment` expands to the written path, and an unknown name fails the start. The command must be an absolute path.
- A plugin that exits within 1 s of its first start fails the service. Later exits restart it with exponential backoff (1–30 s). Stopping sends SIGTERM to the plugin and, after 1 s, SIGKILL to its process group.
- Plugins get their own process group and `PDEATHSIG`; every fork happens on a pinned thread, because the kernel ties `PDEATHSIG` to the forking thread and a JNI caller's thread may exit.
- `protectPath` serves the protect-go protocol (one socket over `SCM_RIGHTS`, one reply byte) through the platform interface's `autoDetectInterfaceControl`. With `verifyPeer`, the peer must descend from the core. The socket persists across reloads. ROOT mode has no protector; its plugins dial a core inbound instead.

Upstream changes are limited to `closePlugins` calls in `CommandServer.Close`/`CloseService` and one line beside the system DNS hook in `cmd_run.go`. The supervisor lives in `native/pluginpool`. Host tests: `go test ./native/pluginpool` (process tests need Linux or Android).

## Updates and releases

- `go.mod` pins the reF1nd source tag. The core supplies the sing-ffi tool dependency. Both modules use their respective `go.sum` files for verification.
- `tidy.yml` checks upstream daily and on demand. It selects the highest semantic version with the `-reF1nd` suffix, including stable and preview tags. Alpha/beta/RC ordering is semantic; stable wins over previews of the same version. Synced original sing-box tags are excluded.
- An update commits the module pins, creates a matching tag, and explicitly dispatches `main.yml` at that tag. Unpublished tags are retried; versions never move backwards.
- `main.yml` builds all four ABIs on pushes, pull requests, and manual runs. Without `release_tag` it uploads workflow artifacts. With a matching tag (optionally suffixed `-android.N`), it creates/verifies the tag after a successful build and publishes the AAR and sources. Already published assets are preserved.

## Credits and license

- [sing-box / reF1nd](https://github.com/reF1nd/sing-box)
- [SagerNet/sing-ffi](https://github.com/SagerNet/sing-ffi)

Original contributions in this repository are licensed under [LGPL-3.0](LICENSE). Upstream and third-party code retain their respective licenses.
