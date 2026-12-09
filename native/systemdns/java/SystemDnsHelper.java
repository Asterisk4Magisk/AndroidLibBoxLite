// Copyright 2026, AsteriskBOX contributors
// SPDX-License-Identifier: GPL-3.0
package libbox.systemdns;

import android.annotation.SuppressLint;
import android.content.Context;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.NetworkRequest;
import android.os.Build;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.IBinder;
import android.os.Looper;
import android.os.ParcelFileDescriptor;
import android.os.Process;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.FileOutputStream;
import java.io.IOException;
import java.io.OutputStream;
import java.net.Inet6Address;
import java.net.InetAddress;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.atomic.AtomicReference;

/** Standalone app_process entry point. No Application, Activity, JNI or DNS queries. */
public final class SystemDnsHelper {
    private final ConnectivityManager connectivity;
    private final HandlerThread worker = new HandlerThread("SystemDnsNetwork");
    // Only the worker accesses the callback state and last published addresses.
    private final Map<Network, State> networks = new HashMap<>();
    private Network active;
    private boolean publishPending;
    private List<String> lastServers;
    private final Object changed = new Object();
    private byte[] snapshot;
    private long generation;

    private static final class State {
        NetworkCapabilities capabilities;
        LinkProperties properties;
    }

    private SystemDnsHelper(Context context) {
        connectivity = context.getSystemService(ConnectivityManager.class);
    }

    public static void main(String[] args) {
        try {
            if (Process.myUid() != 0 || args.length != 1) {
                throw new IllegalArgumentException("System DNS helper requires root and an inherited socket fd");
            }
            int fd = Integer.parseInt(args[0]);
            if (fd < 3) throw new IllegalArgumentException("Invalid system DNS socket fd");
            ParcelFileDescriptor transport = ParcelFileDescriptor.adoptFd(fd);
            Looper.prepareMainLooper();
            SystemDnsHelper helper = new SystemDnsHelper(systemContext());
            // stdin is the inherited socketpair endpoint. Closing the core's
            // endpoint ends this observer without an app lifecycle callback.
            Thread parent = new Thread(() -> {
                try { while (System.in.read() != -1) { } } catch (IOException ignored) { }
                System.exit(0);
            }, "SystemDnsParent");
            parent.setDaemon(true);
            parent.start();
            try (ParcelFileDescriptor owned = transport) {
                helper.run(new FileOutputStream(owned.getFileDescriptor()));
            }
        } catch (Throwable error) {
            error.printStackTrace(System.err);
            System.exit(1);
        }
    }

    // app_process has no app Context. This intentional root-only bootstrap and
    // the death link below are the only hidden-API boundaries; public SDK calls
    // handle Connectivity Binder.
    @SuppressLint("PrivateApi")
    private static Context systemContext() throws ReflectiveOperationException {
        Class<?> activityThread = Class.forName("android.app.ActivityThread");
        Object thread = activityThread.getMethod("systemMain").invoke(null);
        return (Context) activityThread.getMethod("getSystemContext").invoke(thread);
    }

    // Callbacks live in system_server. After it restarts this process would keep
    // running without them and the core would retain stale DNS, so treat the
    // service's death like any other helper failure.
    @SuppressLint("PrivateApi")
    private static void exitWithConnectivityService() throws Exception {
        IBinder service = (IBinder) Class.forName("android.os.ServiceManager")
                .getMethod("getService", String.class).invoke(null, Context.CONNECTIVITY_SERVICE);
        if (service == null) throw new IllegalStateException("Connectivity service unavailable");
        service.linkToDeath(() -> {
            System.err.println("Connectivity service died; system DNS helper exiting");
            System.exit(1);
        }, 0);
    }

    private void run(OutputStream output) throws Exception {
        exitWithConnectivityService();
        worker.start();
        Handler handler = new Handler(worker.getLooper());
        CountDownLatch initialized = new CountDownLatch(1);
        AtomicReference<Throwable> failure = new AtomicReference<>();
        handler.post(() -> {
            try {
                registerCallbacks(handler);
                active = connectivity.getActiveNetwork();
                Map<Network, State> initialNetworks = new HashMap<>();
                for (Network network : connectivity.getAllNetworks()) {
                    State state = new State();
                    state.capabilities = connectivity.getNetworkCapabilities(network);
                    state.properties = connectivity.getLinkProperties(network);
                    initialNetworks.put(network, state);
                }
                // Only callbacks populate the live map. An enumerated network
                // that never matches the request cannot send us onLost.
                publish(selectServers(initialNetworks, active));
            } catch (Throwable error) { failure.set(error); }
            finally { initialized.countDown(); }
        });
        initialized.await();
        if (failure.get() != null) throw new IllegalStateException("Cannot read network DNS", failure.get());
        System.out.print("READY 1\n");
        System.out.flush();
        // The owning core drains this socketpair. Callbacks only replace the
        // latest immutable frame; no DNS query passes through Android.
        serve(output, -1);
    }

    private void registerCallbacks(Handler handler) {
        ConnectivityManager.NetworkCallback callback = new ConnectivityManager.NetworkCallback() {
            @Override public void onAvailable(Network network) {
                networks.putIfAbsent(network, new State());
            }
            @Override public void onCapabilitiesChanged(Network network, NetworkCapabilities caps) {
                State state = networks.get(network);
                if (state == null) return;
                state.capabilities = caps;
                if (state.properties != null) schedulePublish(handler);
            }
            @Override public void onLinkPropertiesChanged(Network network, LinkProperties properties) {
                State state = networks.get(network);
                if (state == null) return;
                state.properties = properties;
                if (state.capabilities != null) schedulePublish(handler);
            }
            @Override public void onLost(Network network) {
                networks.remove(network);
                schedulePublish(handler);
            }
        };
        NetworkRequest.Builder builder = new NetworkRequest.Builder();
        if (Build.VERSION.SDK_INT >= 30) {
            builder.clearCapabilities();
        } else {
            builder.removeCapability(NetworkCapabilities.NET_CAPABILITY_TRUSTED)
                    .removeCapability(NetworkCapabilities.NET_CAPABILITY_NOT_RESTRICTED);
        }
        NetworkRequest request = builder
                .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN).build();
        connectivity.registerNetworkCallback(request, callback, handler);
        connectivity.registerDefaultNetworkCallback(new ConnectivityManager.NetworkCallback() {
            @Override public void onAvailable(Network network) {
                if (network.equals(active)) return;
                active = network;
                schedulePublish(handler);
            }
            @Override public void onLost(Network network) {
                if (!network.equals(active)) return;
                active = null;
                schedulePublish(handler);
            }
        }, handler);
    }

    private void schedulePublish(Handler handler) {
        if (publishPending) return;
        publishPending = true;
        handler.post(() -> {
            publishPending = false;
            try {
                publish(selectServers(networks, active));
            } catch (Throwable error) {
                // Do not leave the core using stale DNS after a failed update.
                error.printStackTrace(System.err);
                System.exit(1);
            }
        });
    }

    private static List<String> selectServers(Map<Network, State> networks, Network active) {
        List<Network> eligible = new ArrayList<>();
        boolean hasValidated = false;
        for (Map.Entry<Network, State> entry : networks.entrySet()) {
            State state = entry.getValue();
            if (state.capabilities != null && state.properties != null
                    && state.capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                    && state.capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
                    && !state.properties.getDnsServers().isEmpty()) {
                eligible.add(entry.getKey());
                hasValidated |= state.capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED);
            }
        }
        eligible.sort((a, b) -> Long.compare(a.getNetworkHandle(), b.getNetworkHandle()));
        boolean hasActive = eligible.contains(active);
        LinkedHashSet<String> servers = new LinkedHashSet<>();
        for (Network network : eligible) {
            State state = networks.get(network);
            if (hasActive ? !network.equals(active) : hasValidated
                    && !state.capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)) continue;
            for (InetAddress address : state.properties.getDnsServers()) {
                if (address.isAnyLocalAddress() || address.isLoopbackAddress() || address.isMulticastAddress()) continue;
                // Preserve Android's scope ID for link-local IPv6 servers.
                String host = address.getHostAddress();
                servers.add(address instanceof Inet6Address ? "[" + host + "]:53" : host + ":53");
                if (servers.size() == 32) return new ArrayList<>(servers);
            }
        }
        return new ArrayList<>(servers);
    }

    private void publish(List<String> servers) throws JSONException {
        if (servers.equals(lastServers)) return;
        byte[] next = (new JSONObject().put("version", 1)
                .put("servers", new JSONArray(servers)).toString() + "\n").getBytes(StandardCharsets.UTF_8);
        lastServers = servers;
        synchronized (changed) {
            snapshot = next;
            generation++;
            changed.notifyAll();
        }
    }

    private void serve(OutputStream output, long sent) throws IOException, InterruptedException {
        for (;;) {
            byte[] next;
            synchronized (changed) {
                while (sent == generation) changed.wait();
                next = snapshot;
                sent = generation;
            }
            output.write(next);
            output.flush();
        }
    }
}
