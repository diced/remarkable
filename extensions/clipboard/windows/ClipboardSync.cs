namespace RMClipboard;

internal sealed class ClipboardSync : IDisposable
{
    private readonly nint window;
    private readonly TabletClient client;
    private readonly System.Windows.Forms.Timer expiry = new(), retry = new();
    private readonly Dictionary<string, long> received = new();
    private (string Id, uint Sequence, long Expires)? owned;
    private (string Hash, long Expires)? sent;
    private (WireFrame Frame, List<(uint Format, ArraySegment<byte> Data)> Formats, uint Sequence)? pendingWrite;
    private (bool Manual, uint Sequence)? pendingRead;
    private uint baseline;
    private bool clearRequested, ownedBySelectedPeer;
    private int retryDelay;
    internal WireFrame? State { get; private set; }
    internal bool? PendingPause { get; private set; }
    private bool? pendingAuto;
    internal bool Paused => PendingPause ?? State?.Paused ?? false;
    internal bool Automatic => pendingAuto ?? State?.Auto ?? false;
    internal bool Ready => State?.Paired == true && !Paused && client.IsConnected;
    internal event Action? Changed;
    internal event Action<string>? Feedback;
    internal event Action<bool?>? PauseIntentChanged;
    private static long Now => DateTimeOffset.UtcNow.ToUnixTimeSeconds();
    private static uint Sequence => WindowsClipboard.GetClipboardSequenceNumber();

    internal ClipboardSync(nint window, TabletClient client)
    {
        this.window = window;
        this.client = client;
        baseline = Sequence;
        expiry.Tick += (_, _) => { expiry.Stop(); ClearOwned(); };
        retry.Tick += (_, _) => Retry();
    }

    // A new connection/policy starts observing from the current clipboard version.
    private void Baseline()
    {
        pendingRead = null;
        pendingWrite = null;
        baseline = Sequence;
        sent = null;
    }

    internal void Disconnected()
    {
        State = null;
        pendingAuto = null;
        Baseline();
        Changed?.Invoke();
    }

    internal void Select(bool? pause)
    {
        Disconnected();
        ownedBySelectedPeer = false;
        ClearOwned();
        received.Clear();
        PendingPause = pause;
    }

    internal void TogglePause()
    {
        bool pause = !Paused;
        PendingPause = pause;
        PauseIntentChanged?.Invoke(pause);
        Baseline();
        if (pause) ClearOwned();
        client.Send(new("settings") { Paused = pause });
        Changed?.Invoke();
    }

    internal void ToggleAutomatic()
    {
        bool desired = !Automatic;
        if (State == null || !client.Send(new("settings") { Auto = desired })) return;
        pendingAuto = desired;
        Baseline();
        Changed?.Invoke();
    }

    internal void Receive(WireFrame frame)
    {
        switch (frame.Op)
        {
            case "state":
                if (frame.Ttl is not (>= 15 and <= 3600) || frame.Auto == null ||
                    frame.Paused == null || frame.Paired == null || frame.Tablet == null) { Disconnected(); return; }
                if (State?.Auto != frame.Auto || State?.Paused != frame.Paused) Baseline();
                State = frame;
                if (PendingPause is bool pause)
                {
                    if (pause != frame.Paused) client.Send(new("settings") { Paused = pause });
                    else { PendingPause = null; PauseIntentChanged?.Invoke(null); }
                }
                if (pendingAuto == frame.Auto) pendingAuto = null;
                if (Paused || State.Paired != true) ClearOwned();
                Changed?.Invoke();
                break;
            case "item":
                ReceiveItem(frame);
                break;
            case "clear":
                pendingWrite = null;
                ClearOwned();
                break;
        }
    }

    private bool Allows(bool manual) => Ready && (manual || (Automatic && State?.Auto == true));

    private void ReportManualImage(WireFrame frame, string message)
    {
        if (frame.Manual == true && frame.Kind == "png") Feedback?.Invoke(message);
    }

    private void ReceiveItem(WireFrame frame)
    {
        pendingWrite = null;
        uint expectedSequence = Sequence;
        long now = Now;
        if (!Allows(frame.Manual == true) || ClipData.FromFrame(frame, now) is not { } clip) return;
        foreach (string id in received.Where(pair => pair.Value <= now).Select(pair => pair.Key).ToArray())
            received.Remove(id);
        if (received.ContainsKey(frame.Id!))
        {
            bool stillOwned = owned is { } current && current.Id == frame.Id && current.Sequence == Sequence;
            client.Send(new(stillOwned ? "ack" : "clear") { Id = frame.Id });
            return;
        }
        if (received.Count >= 8192) return;
        try
        {
            var formats = WindowsClipboard.Prepare(clip, frame.Id!);
            if (formats == null)
            {
                ReportManualImage(frame, "Windows couldn’t decode the image from reMarkable.");
                return;
            }
            pendingRead = null;
            pendingWrite = (frame, formats, expectedSequence);
            retryDelay = 0;
            TryWrite();
        }
        catch (Exception e) when (ClipData.Unsupported(e))
        {
            ReportManualImage(frame, "Windows couldn’t prepare the image for pasting.");
        }
    }

    private void TryWrite()
    {
        if (pendingWrite is not { } item) return;
        var frame = item.Frame;
        if (item.Sequence != Sequence || !Allows(frame.Manual == true))
        {
            pendingWrite = null;
            return;
        }
        if (frame.Expires <= Now)
        {
            pendingWrite = null;
            ReportManualImage(frame, "The image expired before Windows could copy it. Send it again.");
            return;
        }
        try
        {
            var result = WindowsClipboard.Write(window, item.Sequence, item.Formats);
            pendingWrite = null;
            if (result == ClipboardWriteResult.ClipboardChanged) return;
            if (result == ClipboardWriteResult.Failed)
            {
                ReportManualImage(frame, "Windows couldn’t place the image on the clipboard. Send it again.");
                return;
            }
            baseline = Sequence;
            clearRequested = false;
            ownedBySelectedPeer = true;
            sent = null;
            long deadline = frame.Expires!.Value;
            owned = (frame.Id!, baseline, deadline);
            received[frame.Id!] = deadline;
            expiry.Stop();
            expiry.Interval = (int)Math.Clamp(deadline * 1000 - DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(), 1, 3_600_000);
            expiry.Start();
            client.Send(new("ack") { Id = frame.Id });
            ReportManualImage(frame, "Image copied from reMarkable. Paste with Ctrl+V.");
        }
        catch (ClipboardBusyException) { ScheduleRetry(); }
    }

    internal void ClipboardChanged()
    {
        uint current = Sequence;
        if (baseline == current) return;
        baseline = current;
        if (owned is { } old && old.Sequence != current)
        {
            owned = null;
            clearRequested = false;
            expiry.Stop();
            if (Ready && ownedBySelectedPeer) client.Send(new("clear") { Id = old.Id });
        }
        if (Allows(false)) Send(false);
    }

    internal void Send(bool manual)
    {
        if (!Allows(manual)) return;
        pendingRead = (manual, Sequence);
        retryDelay = 0;
        TryRead();
    }

    private void TryRead()
    {
        if (pendingRead is not { } request) return;
        pendingRead = null;
        if (!Allows(request.Manual) || State?.Ttl is not int ttl || request.Sequence != Sequence) return;
        try
        {
            var clip = WindowsClipboard.Read(window, request.Sequence, out uint renderedSequence);
            if (clip == null || renderedSequence != Sequence)
            {
                if (request.Manual) Feedback?.Invoke("No shareable clipboard item");
                return;
            }
            var frame = clip.CreateFrame(request.Manual, ttl);
            if (!request.Manual && sent is { } previous && previous.Expires > Now && previous.Hash == frame.Hash) return;
            if (client.Send(frame))
            {
                sent = (frame.Hash!, frame.Expires!.Value);
                // The renderer can post a second update for the snapshot we just queued.
                if (baseline == request.Sequence) baseline = renderedSequence;
                if (request.Manual) Feedback?.Invoke("Queued for reMarkable");
            }
            else if (request.Manual) Feedback?.Invoke("Couldn’t queue this item");
        }
        catch (ClipboardBusyException) { pendingRead = request; ScheduleRetry(); }
        catch (Exception e) when (ClipData.Unsupported(e))
        {
            if (request.Manual) Feedback?.Invoke("Unsupported clipboard format");
        }
    }

    internal void ClearOwned()
    {
        if (owned is not { } item) return;
        clearRequested = true;
        try
        {
            if (WindowsClipboard.ClearOwned(window, item.Id, item.Sequence))
            {
                expiry.Stop();
                owned = null;
                clearRequested = false;
            }
            else ScheduleRetry();
        }
        catch (ClipboardBusyException) { ScheduleRetry(); }
    }

    private void ScheduleRetry()
    {
        if (retry.Enabled) return;
        retryDelay = Math.Clamp(retryDelay * 2, 75, 1500);
        retry.Interval = retryDelay;
        retry.Start();
    }

    private void Retry()
    {
        retry.Stop();
        TryWrite();
        if (clearRequested) ClearOwned();
        if (retryDelay == 1500 && pendingRead is { } read)
        {
            if (read.Manual) Feedback?.Invoke("Clipboard is busy. Try sending again.");
            pendingRead = null;
        }
        else TryRead();
    }

    internal void Wake()
    {
        if (owned is { } item && item.Expires <= Now) ClearOwned();
    }

    public void Dispose()
    {
        ClearOwned();
        expiry.Dispose();
        retry.Dispose();
    }
}
