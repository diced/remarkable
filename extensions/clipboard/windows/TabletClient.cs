using System.Buffers;
using System.Net;
using System.Text.Json;
using System.Text.Json.Serialization;
using System.Threading.Channels;
using Zeroconf;

namespace RMClipboard;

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
}

internal sealed class TabletClient : IDisposable
{
    // Match rmucd's limit, including the LF added by the writer.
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
    private ChannelWriter<WireFrame>? outgoing;
    internal bool IsConnected => outgoing != null;
    internal IReadOnlyList<Peer> Peers => pairings.Peers;
    internal bool NeedsNewPairing => pairings.NeedsNewPairing;
    internal event Action<WireFrame>? Received;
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

    // Called on the tray thread. Each connection owns its own queue. Items cannot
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

    internal bool Send(WireFrame frame) =>
        (frame.Data?.Length ?? 0) <= MaxPayload && outgoing?.TryWrite(frame) == true;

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

    private async Task ReconnectAsync(Peer peer, CancellationToken ct)
    {
        int delay = 1;
        while (true)
        {
            ct.ThrowIfCancellationRequested();
            var routes = await RoutesAsync(peer, ct);
            foreach (var route in routes)
            {
                ct.ThrowIfCancellationRequested();
                bool connected = false;
                try
                {
                    await SessionAsync(peer, route.Host, route.Port, () => connected = true, ct);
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
                if (connected) { delay = 1; break; }
            }
            await Task.Delay(TimeSpan.FromSeconds(delay), ct);
            delay = Math.Min(delay * 2, 60);
        }
    }

    private async Task SessionAsync(Peer peer, string host, int port, Action ready, CancellationToken ct)
    {
        using var session = CancellationTokenSource.CreateLinkedTokenSource(ct);
        // Also bound the interval between TLS authentication and the first rmuc state.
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
        var reader = ReadAsync(process.StandardOutput.BaseStream, async frame =>
        {
            if (frame.Op == "state")
            {
                if (frame.Paired != true || frame.Mac != true || frame.Auto == null ||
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
            await OnUiAsync(() =>
            {
                outgoing = frames.Writer;
                Received?.Invoke(frame);
            }, token);
        }, token);
        try
        {
            var completed = await Task.WhenAny(reader, writer);
            await completed;
        }
        finally
        {
            frames.Writer.TryComplete();
            session.Cancel();
            // Observe all three pipes before releasing the process. A queued item
            // belongs to this session and is discarded if the session closes.
            try { await Task.WhenAll(reader, writer, stderr); }
            catch (Exception) when (token.IsCancellationRequested) { }
        }
    }

    private static async Task WriteAsync(Stream input, ChannelReader<WireFrame> queue, CancellationToken ct)
    {
        byte[] newline = [(byte)'\n'];
        await foreach (var frame in queue.ReadAllAsync(ct))
        {
            if (frame.Op == "item" && frame.Expires <= DateTimeOffset.UtcNow.ToUnixTimeSeconds()) continue;
            byte[] bytes = JsonSerializer.SerializeToUtf8Bytes(frame, Json);
            if (bytes.Length >= MaxFrame) throw new InvalidDataException("Clipboard frame too large.");
            await input.WriteAsync(bytes, ct);
            await input.WriteAsync(newline, ct);
            await input.FlushAsync(ct);
        }
    }

    private static async Task ReadAsync(Stream output, Func<WireFrame, Task> deliver, CancellationToken ct)
    {
        byte[] chunk = ArrayPool<byte>.Shared.Rent(32768);
        MemoryStream? partial = null;
        try
        {
            int count;
            while ((count = await output.ReadAsync(chunk.AsMemory(), ct)) != 0)
            {
                int start = 0;
                while (start < count)
                {
                    int end = Array.IndexOf(chunk, (byte)'\n', start, count - start);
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
                    await deliver(frame ?? throw new InvalidDataException("Empty clipboard frame."));
                    start = end + 1;
                }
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
