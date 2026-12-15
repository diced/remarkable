using System.Buffers;
using System.Diagnostics;
using System.Net;
using System.Net.NetworkInformation;
using System.Text.Json;
using System.Text.Json.Serialization;
using System.Threading.Channels;
using Zeroconf;

namespace Rmcsv.Clipboard;

internal sealed record WireFrame(string Op)
{
    public string? Id { get; init; }
    public string? Kind { get; init; }
    public string? Hash { get; init; }
    public byte[]? Data { get; init; }
    public long? Expires { get; init; }
    public bool? Manual { get; init; }
    public bool? Auto { get; init; }
    public bool? Paused { get; init; }
    public bool? Tablet { get; init; }
    public bool? Paired { get; init; }
    public bool? Mac { get; init; }
    public int? Ttl { get; init; }

    [JsonIgnore] internal int SendVersion { get; init; }
}

internal readonly record struct FrameStart(int ConsentVersion, uint Sequence);

internal sealed class TabletClient : IDisposable
{
    // Match the tablet daemon’s limit, including the LF added by the writer.
    private const int MaxPayload = 8 << 20;
    private const int MaxFrame = (MaxPayload + 2) / 3 * 4 + 2048;
    private const int DefaultPort = 48723;
    private const string ServiceType = "_rmuc._tcp.local.";
    private static readonly JsonSerializerOptions Json = new()
    {
        PropertyNamingPolicy = JsonNamingPolicy.CamelCase,
        DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull
    };

    private readonly SynchronizationContext ui;
    private readonly Pairings pairings = new();
    private readonly SemaphoreSlim enrollment = new(1, 1);
    private readonly CancellationTokenSource lifetime = new();
    private CancellationTokenSource? connection;
    private Task worker = Task.CompletedTask;
    private (ChannelWriter<WireFrame> Writer, CancellationTokenSource Session)? outgoing;
    internal bool IsConnected => outgoing is { Session.IsCancellationRequested: false };
    internal IReadOnlyList<Peer> Peers => pairings.Peers;
    private int consentVersion, sendVersion;
    internal int ConsentVersion => Volatile.Read(ref consentVersion);
    private int SendVersion => Volatile.Read(ref sendVersion);

    // Tablet settings can precede a valid new item in the same pipe read.
    // Only local consent changes invalidate that incoming batch as well.
    internal void InvalidateSends() => Interlocked.Increment(ref sendVersion);

    internal void InvalidateTransfers()
    {
        InvalidateSends();
        Interlocked.Increment(ref consentVersion);
    }

    internal event Action<Delivery>? Received;
    internal event Action<string>? StatusChanged;

    internal TabletClient(SynchronizationContext ui) => this.ui = ui;

    internal async Task<Peer> PairAsync(string address, Func<string, CancellationToken, bool> confirm, CancellationToken ct)
    {
        using var cancel = CancellationTokenSource.CreateLinkedTokenSource(ct, lifetime.Token);
        await enrollment.WaitAsync(cancel.Token);
        try { return await pairings.PairAsync(address, DefaultPort, confirm, cancel.Token); }
        finally { enrollment.Release(); }
    }

    internal async Task UnpairAsync(Peer peer, CancellationToken ct)
    {
        using var cancel = CancellationTokenSource.CreateLinkedTokenSource(ct, lifetime.Token);
        await enrollment.WaitAsync(cancel.Token);
        try
        {
            var routes = await RoutesAsync(peer, cancel.Token);
            await pairings.UnpairAsync(peer, routes, cancel.Token);
        }
        finally { enrollment.Release(); }
    }

    internal void Forget(Peer peer) => pairings.Forget(peer);
    internal Peer SetManualHost(Peer peer, string? host) => pairings.SetManualHost(peer, host);

    // Called on the UI thread. Each connection owns its own queue. Items cannot
    // cross a peer switch, and disconnected clients never accumulate a clipboard.
    internal void Connect(Peer? peer)
    {
        StopConnection();
        if (peer == null)
        {
            StatusChanged?.Invoke("Disconnected");
            return;
        }
        var run = new CancellationTokenSource();
        connection = run;
        StatusChanged?.Invoke("Connecting");
        worker = Task.Run(async () =>
        {
            try { await ReconnectAsync(peer, run.Token); }
            catch (Exception) when (run.IsCancellationRequested) { }
            catch (Exception)
            {
                await OnUiAsync(() => { outgoing = null; StatusChanged?.Invoke("Disconnected"); }, run.Token);
            }
        });
    }

    private void StopConnection()
    {
        outgoing = null;
        if (connection is not { } previous) return;
        connection = null;
        previous.Cancel();
        // The worker can still be reading the token as the helper exits. Release the
        // source only after the worker (including UI dispatch) is finished.
        _ = worker.ContinueWith(completed =>
        {
            _ = completed.Exception;
            previous.Dispose();
        }, CancellationToken.None, TaskContinuationOptions.ExecuteSynchronously, TaskScheduler.Default);
    }

    internal ValueTask<bool> WaitForSpaceAsync(CancellationToken ct) =>
        outgoing is { Session.IsCancellationRequested: false } active
            ? active.Writer.WaitToWriteAsync(ct)
            : ValueTask.FromResult(false);

    internal bool Send(WireFrame frame)
    {
        if (outgoing is not { } active || active.Session.IsCancellationRequested ||
            (frame.Data?.Length ?? 0) > MaxPayload) return false;
        if (frame.Op == "item") frame = frame with { SendVersion = SendVersion };
        if (active.Writer.TryWrite(frame)) return true;
        if (frame.Op != "item")
        {
            // Completing a full queue would drain copies ahead of the rejected
            // pause or opt-out. Abort just this session and reconcile on reconnect.
            outgoing = null;
            active.Session.Cancel();
        }
        return false;
    }

    private async Task OnUiAsync(Action action, CancellationToken ct)
    {
        ct.ThrowIfCancellationRequested();
        var done = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        ui.Post(_ =>
        {
            try { if (!ct.IsCancellationRequested) action(); done.TrySetResult(); }
            catch (Exception ex) { done.TrySetException(ex); }
        }, null);
        await done.Task.WaitAsync(ct);
    }

    private static async Task<List<(string Host, int Port)>> RoutesAsync(Peer peer, CancellationToken ct)
    {
        if (peer.ManualHost is { } manual) return [(manual, DefaultPort)];
        var routes = new List<(string, int)>();
        try
        {
            var hosts = await ZeroconfResolver.ResolveAsync(ServiceType, TimeSpan.FromSeconds(1), retries: 1,
                cancellationToken: ct);
            foreach (var host in hosts)
            foreach (var service in host.Services.Values)
            {
                if (!string.Equals(service.Name, ServiceType, StringComparison.OrdinalIgnoreCase) ||
                    service.Port is < 1 or > 65535 || !service.Properties.Any(properties =>
                        properties.TryGetValue("v", out var version) && version == "2" &&
                        properties.TryGetValue("id", out var id) && id == peer.ServiceId)) continue;
                foreach (var address in host.IPAddresses)
                {
                    if (routes.Count >= 8) break;
                    if (IPAddress.TryParse(address, out _) && Pairings.ValidHost(address) &&
                        !routes.Contains((address, service.Port))) routes.Add((address, service.Port));
                }
            }
        }
        catch (Exception) when (!ct.IsCancellationRequested)
        {
            // mDNS may be unavailable on isolated WLANs, VPNs, or busy interfaces.
        }
        var fallback = (peer.Host, DefaultPort);
        if (!routes.Contains(fallback)) routes.Add(fallback);
        return routes;
    }

    private static bool HasAddress()
    {
        // A tunnel or USB link can be the tablet's only route. Internet
        // connectivity is irrelevant to both discovery and manual pairing.
        try
        {
            return NetworkInterface.GetAllNetworkInterfaces().Any(adapter =>
                adapter.OperationalStatus == OperationalStatus.Up &&
                adapter.NetworkInterfaceType != NetworkInterfaceType.Loopback &&
                adapter.GetIPProperties().UnicastAddresses.Count != 0);
        }
        catch (NetworkInformationException) { return true; } // Let the connection decide.
    }

    private async Task ReconnectAsync(Peer peer, CancellationToken ct)
    {
        int delay = 1;
        while (true)
        {
            ct.ThrowIfCancellationRequested();
            if (!HasAddress())
            {
                await OnUiAsync(() => StatusChanged?.Invoke("Waiting for a network connection"), ct);
                // Avoid starting discovery or a new TLS helper while fully offline.
                // Recheck occasionally if the adapter omits its change notification.
                do { await WaitForRouteChangeAsync(60, ct, offline: true); } while (!HasAddress());
                delay = 1;
                ct.ThrowIfCancellationRequested();
            }
            var routes = await RoutesAsync(peer, ct);
            foreach (var route in routes)
            {
                ct.ThrowIfCancellationRequested();
                // Keep the cancellation source alive until the controller releases its writer.
                using var session = CancellationTokenSource.CreateLinkedTokenSource(ct);
                long? connectedSince = null;
                try
                {
                    await SessionAsync(peer, route.Host, route.Port, () => connectedSince = Stopwatch.GetTimestamp(), session);
                }
                catch (Exception) when (!ct.IsCancellationRequested)
                {
                    // The pinned TLS connection or the authenticated frame stream closed.
                }
                await OnUiAsync(() =>
                {
                    outgoing = null;
                    StatusChanged?.Invoke("Waiting for tablet");
                }, ct);
                if (connectedSince is long start)
                {
                    // A link that repeatedly drops just after authentication still needs backoff.
                    if (Stopwatch.GetElapsedTime(start) >= TimeSpan.FromSeconds(30)) delay = 1;
                    break;
                }
            }
            delay = await WaitForRouteChangeAsync(delay, ct) ? 1 : Math.Min(delay * 2, 60);
        }
    }

    // Wi-Fi or Tailscale can return during a long backoff. Only wake a waiting
    // connection, so interface changes don't interrupt an established transfer.
    private static async Task<bool> WaitForRouteChangeAsync(int seconds, CancellationToken ct, bool offline = false)
    {
        var timeout = TimeSpan.FromSeconds(seconds);
        var changed = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        void Wake(object? sender, EventArgs args) => changed.TrySetResult();
        try { NetworkChange.NetworkAddressChanged += Wake; }
        catch (NetworkInformationException) { await Task.Delay(timeout, ct); return false; }
        try
        {
            // Close the gap between checking the adapters and subscribing.
            if (offline && HasAddress()) return true;
            await changed.Task.WaitAsync(timeout, ct);
            return true;
        }
        catch (TimeoutException) { return false; }
        finally { NetworkChange.NetworkAddressChanged -= Wake; }
    }

    private async Task SessionAsync(Peer peer, string host, int port, Action ready, CancellationTokenSource session)
    {
        // Also bound the interval between TLS authentication and the first tablet state.
        session.CancelAfter(TimeSpan.FromSeconds(12));
        var token = session.Token;
        using var process = Pairings.Connect(peer, host, port);
        using var kill = token.Register(() => Pairings.Kill(process));
        var frames = Channel.CreateBounded<WireFrame>(new BoundedChannelOptions(3)
        {
            SingleReader = true, SingleWriter = true, FullMode = BoundedChannelFullMode.Wait
        });
        var stderr = process.StandardError.BaseStream.CopyToAsync(Stream.Null, token);
        var writer = WriteAsync(process.StandardInput.BaseStream, frames.Reader, token);
        bool receivedState = false;
        var reader = ReadAsync(process.StandardOutput.BaseStream, async (frame, start) =>
        {
            if (frame.Op == "state")
            {
                if (frame.Data != null || frame.Paired != true || frame.Mac != true || frame.Auto == null ||
                    frame.Paused == null || frame.Tablet == null || frame.Ttl is null or < 15 or > 3600)
                    throw new InvalidDataException("Invalid tablet settings.");
            }
            else if (!receivedState || frame.Op is not ("clear" or "item"))
                throw new InvalidDataException("Unexpected tablet frame.");

            if (!receivedState)
            {
                session.CancelAfter(Timeout.InfiniteTimeSpan);
                receivedState = true;
                ready();
            }
            // Hashing, PNG decoding and DIB conversion run on this worker. Dispatch
            // in order and keep only one prepared delivery in flight.
            token.ThrowIfCancellationRequested();
            var delivery = Delivery.Prepare(frame, start, ConsentVersion);
            if (delivery == null) return;
            await OnUiAsync(() =>
            {
                outgoing = (frames.Writer, session);
                Received?.Invoke(delivery);
            }, token);
        }, token);
        try
        {
            var completed = await Task.WhenAny(reader, writer);
            await completed;
        }
        finally
        {
            session.Cancel();
            frames.Writer.TryComplete();
            // Observe all three pipes before releasing the process. A queued item
            // belongs to this session and is discarded if the session closes.
            try { await Task.WhenAll(reader, writer, stderr); }
            catch (Exception) when (token.IsCancellationRequested) { }
        }
    }

    private bool Stale(WireFrame frame) => frame.Op == "item" &&
        (frame.SendVersion != SendVersion || frame.Expires <= DateTimeOffset.UtcNow.ToUnixTimeSeconds());

    private async Task WriteAsync(Stream input, ChannelReader<WireFrame> queue, CancellationToken ct)
    {
        byte[] newline = [(byte)'\n'];
        // An idle async iterator can retain its most recent payload until the next send.
        while (await queue.WaitToReadAsync(ct))
        {
            while (queue.TryRead(out var frame))
            {
                ct.ThrowIfCancellationRequested();
                if (Stale(frame)) continue;
                byte[] bytes = JsonSerializer.SerializeToUtf8Bytes(frame, Json);
                if (bytes.Length >= MaxFrame) throw new InvalidDataException("Clipboard frame too large.");
                if (Stale(frame)) continue;
                await input.WriteAsync(bytes, ct);
                await input.WriteAsync(newline, ct);
                await input.FlushAsync(ct);
            }
        }
    }

    private async Task ReadAsync(Stream output, Func<WireFrame, FrameStart, Task> deliver, CancellationToken ct)
    {
        byte[] chunk = ArrayPool<byte>.Shared.Rent(32768);
        MemoryStream? partial = null;
        FrameStart first = default;
        try
        {
            int count;
            while ((count = await output.ReadAsync(chunk.AsMemory(), ct)) != 0)
            {
                // Keep the first byte's destination across split frames. Lines sharing
                // a read already arrived before any earlier dispatch can block this worker.
                int start = 0;
                FrameStart batch = default;
                while (start < count)
                {
                    ct.ThrowIfCancellationRequested();
                    int end = Array.IndexOf(chunk, (byte)'\n', start, count - start);
                    if (start == 0 && (partial == null || (end >= 0 && end + 1 < count)))
                        batch = new(ConsentVersion, WindowsClipboard.GetClipboardSequenceNumber());
                    if (partial == null) first = batch;
                    int length = (end < 0 ? count : end) - start;
                    if ((partial?.Length ?? 0) + length >= MaxFrame)
                        throw new InvalidDataException("Clipboard frame too large.");
                    if (end == -1)
                    {
                        (partial ??= new MemoryStream()).Write(chunk, start, length);
                        break;
                    }
                    WireFrame? frame;
                    if (partial == null) frame = JsonSerializer.Deserialize<WireFrame>(chunk.AsSpan(start, length), Json);
                    else
                    {
                        partial.Write(chunk, start, length);
                        frame = JsonSerializer.Deserialize<WireFrame>(partial.GetBuffer().AsSpan(0, (int)partial.Length), Json);
                        partial.Dispose();
                        partial = null;
                    }
                    await deliver(frame ?? throw new InvalidDataException("Empty clipboard frame."), first);
                    start = end + 1;
                }
                Array.Clear(chunk, 0, count);
            }
        }
        finally { partial?.Dispose(); ArrayPool<byte>.Shared.Return(chunk, clearArray: true); }
    }

    public void Dispose()
    {
        StopConnection();
        lifetime.Cancel();
        lifetime.Dispose();
    }
}
