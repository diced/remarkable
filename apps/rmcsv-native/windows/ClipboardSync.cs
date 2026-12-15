namespace Rmcsv.Clipboard;

internal sealed class ClipboardSync : IDisposable
{
    private const string ClipboardReplaced = "Clipboard changed before the manual send.";
    private readonly ClipboardWindow window;
    private readonly TabletClient client;
    private readonly System.Windows.Forms.Timer expiry = new(), retry = new();
    private readonly Dictionary<string, long> received = new();
    private long nextExpiry = long.MaxValue;
    private (string Id, uint Sequence, long Expires)? owned;
    private (string Hash, long Expires)? sent;
    private Delivery? pendingWrite;
    private (string Id, FrameStart Start, long Expires)? interruptedWrite;
    private (bool Manual, uint Sequence, long? RetryExpiry)? pendingRead;
    private CancellationTokenSource? preparing;
    private uint baseline;
    private bool clearRequested, ownedBySelectedPeer;
    private int retryDelay;
    internal WireFrame? State { get; private set; }
    internal bool? PendingPause { get; private set; }
    private bool? pendingAuto;
    private bool lastPaused;
    // Offline controls describe the last confirmed state of this tablet.
    // Ready still requires a live, unpaused state from the current session.
    internal bool Paused => PendingPause ?? State?.Paused ?? lastPaused;
    // A paired tablet may have sync enabled. This PC must opt in separately.
    internal bool AutomaticConsent { get; set; }
    internal bool Automatic => AutomaticConsent && pendingAuto == null && State?.Auto == true;
    internal bool AutomaticSelection => pendingAuto ?? Automatic;
    internal bool Ready => State is { Paired: true, Paused: false } && !Paused && client.IsConnected;
    internal event Action? Changed;
    internal event Action<string>? Feedback;
    internal event Action<bool>? ManualImageAvailable;
    internal event Action<bool?>? PauseIntentChanged;
    internal event Action<bool>? DisableAutoChanged;
    internal event Action<bool>? AutomaticConsentChanged;
    private static long Now => DateTimeOffset.UtcNow.ToUnixTimeSeconds();
    private static uint Sequence => WindowsClipboard.GetClipboardSequenceNumber();

    internal ClipboardSync(ClipboardWindow window, TabletClient client)
    {
        this.window = window;
        this.client = client;
        expiry.Tick += (_, _) => UpdateExpiry();
        retry.Tick += (_, _) => Retry();
    }

    // Manual sends verify the version at capture and after encoding. Observe
    // changes only for automatic sends or to clear a replaced tablet item.
    private void ObserveChanges() => window.Listen(Allows(false) || (Ready && owned != null));

    // A new connection/policy starts observing from the current clipboard version.
    private void Baseline()
    {
        CancelRead();
        pendingWrite = null;
        if (!clearRequested) retry.Stop();
        ObserveChanges();
        if (Ready && (Automatic || owned != null))
        {
            // The clipboard may have changed while the listener was disconnected.
            uint current = Sequence;
            RetireIfReplaced(current);
            if (Automatic) baseline = current;
        }
        sent = null;
    }

    internal void Disconnected()
    {
        // Drop the payload but keep the original version across reconnects to this peer.
        if (pendingWrite is { } item)
            interruptedWrite = (item.Frame.Id!, item.Start, item.Frame.Expires!.Value);
        if (State?.Paused is bool paused) lastPaused = paused;
        State = null;
        // An unconfirmed opt-out must still apply after the next handshake.
        if (pendingAuto == true) pendingAuto = null;
        Baseline();
        Changed?.Invoke();
    }

    internal void Select(bool? pause, bool disableAuto)
    {
        Disconnected();
        interruptedWrite = null;
        ownedBySelectedPeer = false;
        ClearOwned();
        received.Clear();
        nextExpiry = long.MaxValue;
        lastPaused = false;
        PendingPause = pause;
        pendingAuto = disableAuto ? false : null;
    }

    private void ConsentChanged()
    {
        client.InvalidateTransfers();
        if (pendingWrite is { } item) Discard(item.Frame);
        Baseline();
    }

    internal void TogglePause()
    {
        bool pause = !Paused;
        PendingPause = pause;
        ConsentChanged();
        PauseIntentChanged?.Invoke(pause);
        if (pause) ClearOwned();
        client.Send(new("settings") { Paused = pause });
        Changed?.Invoke();
    }

    private void SetAutomaticConsent(bool value)
    {
        if (AutomaticConsent == value) return;
        AutomaticConsent = value;
        AutomaticConsentChanged?.Invoke(value);
    }

    internal void ToggleAutomatic()
    {
        if (State == null) return;
        bool desired = !AutomaticSelection;
        // The tablet doesn't reply to a no-op. Enabling just this PC's consent
        // must not leave a pending request masking later tablet changes.
        bool needsChange = pendingAuto.HasValue || State.Auto != desired;
        if (needsChange && !client.Send(new("settings") { Auto = desired }) && desired) return;
        bool updateDisable = !desired || pendingAuto == false;
        // Keep a pending enable visible only in the UI. A dropped request
        // must never turn into stored consent on a later connection.
        pendingAuto = needsChange ? desired : null;
        SetAutomaticConsent(desired && !needsChange);
        ConsentChanged();
        if (updateDisable) DisableAutoChanged?.Invoke(!desired);
        Changed?.Invoke();
    }

    internal void Receive(Delivery delivery)
    {
        var frame = delivery.Frame;
        switch (frame.Op)
        {
            case "state":
                if (frame.Ttl is not (>= 15 and <= 3600) || frame.Auto == null ||
                    frame.Paused == null || frame.Paired == null || frame.Tablet == null) { Disconnected(); return; }
                // Receipts and clipboard replacements can repeat the same state.
                // Reconcile any pending settings even if nothing changed.
                if (State == frame && PendingPause == null && pendingAuto == null) return;
                bool policyChanged = State?.Auto != frame.Auto || State?.Paused != frame.Paused ||
                    State?.Paired != frame.Paired || State?.Ttl != frame.Ttl;
                State = frame;
                bool enabled = pendingAuto == true && frame.Auto == true;
                if (pendingAuto == frame.Auto)
                {
                    if (pendingAuto == false) DisableAutoChanged?.Invoke(false);
                    pendingAuto = null;
                    if (enabled) SetAutomaticConsent(true);
                }
                else if (pendingAuto == false) client.Send(new("settings") { Auto = false });
                // A rapid off/on can confirm the same remote state as before.
                // Start listening from the version at confirmation, never earlier.
                if (policyChanged || enabled)
                {
                    client.InvalidateSends();
                    Baseline();
                }
                if (PendingPause is bool pause)
                {
                    if (pause != frame.Paused) client.Send(new("settings") { Paused = pause });
                    else { PendingPause = null; PauseIntentChanged?.Invoke(null); }
                }
                if (Paused || State.Paired != true) ClearOwned();
                Changed?.Invoke();
                break;
            case "item":
                ReceiveItem(delivery);
                break;
            case "clear":
                pendingWrite = null;
                interruptedWrite = null;
                ClearOwned();
                break;
        }
    }

    private bool Allows(bool manual) => Ready && (manual || Automatic);

    private void ReportManualImage(WireFrame frame, string message)
    {
        if (frame.Manual == true && frame.Kind == "png") Feedback?.Invoke(message);
    }

    private bool Allows(Delivery item) =>
        item.Start.ConsentVersion == client.ConsentVersion && Allows(item.Frame.Manual == true);

    private void ReceiveItem(Delivery item)
    {
        pendingWrite = null;
        var frame = item.Frame;
        long now = Now;
        if (now >= nextExpiry)
        {
            nextExpiry = long.MaxValue;
            foreach (var (id, expires) in received)
            {
                if (expires <= now) received.Remove(id);
                else nextExpiry = Math.Min(nextExpiry, expires);
            }
        }
        if (interruptedWrite is { } previous && previous.Id == frame.Id && previous.Expires > now)
            item = item with { Start = previous.Start };
        interruptedWrite = null;
        uint current = Sequence;
        bool ours = owned is { } active && active.Sequence == current && WindowsClipboard.IsOwner(window.Handle);
        if (received.ContainsKey(frame.Id!))
        {
            bool stillOwned = ours && owned?.Id == frame.Id && Allows(item);
            client.Send(new(stillOwned ? "ack" : "clear") { Id = frame.Id });
            return;
        }
        if (received.Count >= 8192) return;
        if (!Allows(item))
        {
            Discard(frame);
            return;
        }
        if (item.Start.Sequence != current)
        {
            // Back-to-back tablet items can share a single pipe read. Only our
            // preceding write can advance the version on the tablet's behalf.
            if (!ours) { Superseded(frame); return; }
            item = item with { Start = item.Start with { Sequence = current } };
        }
        if (item.Formats == null)
        {
            ReportManualImage(frame, "Windows couldn’t prepare the image for pasting.");
            return;
        }
        CancelRead("A tablet copy interrupted the manual send.");
        pendingWrite = item;
        retryDelay = 0;
        TryWrite();
    }

    private void Remember(WireFrame frame)
    {
        long deadline = frame.Expires!.Value;
        received[frame.Id!] = deadline;
        nextExpiry = Math.Min(nextExpiry, deadline);
    }

    private void Discard(WireFrame frame)
    {
        // Keep a tombstone if the clear command cannot reach the tablet before reconnect.
        Remember(frame);
        client.Send(new("clear") { Id = frame.Id });
    }

    private void Superseded(WireFrame frame)
    {
        Discard(frame);
        ReportManualImage(frame, "Kept the newer item on your Windows clipboard.");
    }

    private void TryWrite()
    {
        if (pendingWrite is not { Formats: { } formats } item) return;
        var frame = item.Frame;
        if (!Allows(item))
        {
            pendingWrite = null;
            Discard(frame);
            return;
        }
        if (item.Start.Sequence != Sequence)
        {
            pendingWrite = null;
            Superseded(frame);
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
            var result = WindowsClipboard.Write(window.Handle, item.Start.Sequence, formats);
            pendingWrite = null;
            if (result == ClipboardWriteResult.Failed)
            {
                ReportManualImage(frame, "Windows couldn’t place the image on the clipboard. Send it again.");
                return;
            }
            uint writtenSequence = Sequence;
            if (result == ClipboardWriteResult.ClipboardChanged || !WindowsClipboard.IsOwner(window.Handle))
            {
                Superseded(frame);
                return;
            }
            baseline = writtenSequence;
            clearRequested = false;
            ownedBySelectedPeer = true;
            sent = null;
            owned = (frame.Id!, baseline, frame.Expires!.Value);
            ObserveChanges();
            Remember(frame);
            if (!UpdateExpiry())
            {
                ReportManualImage(frame, "The image expired before Windows could copy it. Send it again.");
                return;
            }
            client.Send(new("ack") { Id = frame.Id });
            ManualImageAvailable?.Invoke(frame.Manual == true && frame.Kind == "png");
        }
        catch (ClipboardBusyException) { ScheduleRetry(); }
    }

    private void RetireIfReplaced(uint current)
    {
        // Windows can report zero while the clipboard is inaccessible.
        if (current == 0 || owned is not { } old || old.Sequence == current) return;
        bool notifyTablet = Ready && ownedBySelectedPeer;
        ForgetOwned();
        if (notifyTablet) client.Send(new("clear") { Id = old.Id });
    }

    internal void ClipboardChanged()
    {
        uint current = Sequence;
        if (current == 0) return;
        RetireIfReplaced(current);
        if (baseline == current) return;
        baseline = current;
        if (pendingRead is { } waiting && waiting.Sequence != current) CancelRead(ClipboardReplaced);
        if (pendingRead is not { Manual: true } && Allows(false)) Send(false);
    }

    internal void Send(bool manual, uint? version = null)
    {
        if (!Allows(manual))
        {
            if (manual) Feedback?.Invoke(Paused ? "Synchronization is paused." : "Tablet disconnected. Send again when connected.");
            return;
        }
        uint current = Sequence;
        if (version.HasValue && version != current)
        {
            if (manual) Feedback?.Invoke(ClipboardReplaced);
            return;
        }
        if (pendingRead is { } previous && previous.Sequence == current && (previous.Manual || !manual)) return;
        preparing?.Cancel();
        pendingRead = (manual, current, null);
        retryDelay = 0;
        TryRead();
    }

    private void CancelRead(string message = "Manual send canceled before it was queued.")
    {
        bool manual = pendingRead is { Manual: true };
        preparing?.Cancel();
        pendingRead = null;
        if (manual) Feedback?.Invoke(message);
    }

    private async void TryRead()
    {
        // At most one snapshot is being encoded. During a burst, retain just the
        // newest version number and capture it once the previous worker returns.
        if (preparing != null || pendingRead is not { } request) return;
        if (!Allows(request.Manual) || State?.Ttl is not int ttl || request.RetryExpiry <= Now)
        {
            CancelRead();
            return;
        }
        if (request.Sequence != Sequence) { CancelRead(ClipboardReplaced); return; }

        WindowsClipboard.Snapshot? source;
        uint rendered;
        try { source = WindowsClipboard.Capture(window.Handle, request.Sequence, out rendered); }
        catch (ClipboardBusyException) { ScheduleRetry(); return; }
        catch (Exception e) when (ClipData.Unsupported(e)) { CancelRead("Unsupported clipboard format"); return; }

        if (pendingRead != request) { source?.Dispose(); return; }
        bool replaced = rendered != Sequence || (source == null && rendered != request.Sequence);
        if (source == null || replaced)
        {
            source?.Dispose();
            CancelRead(replaced ? ClipboardReplaced : "No shareable clipboard item");
            return;
        }

        // Delayed rendering can advance the sequence under our lock. Ignore its
        // own update, but cancel preparation immediately on a subsequent copy.
        if (baseline == request.Sequence) baseline = rendered;
        pendingRead = (request.Manual, rendered, request.RetryExpiry);
        WireFrame? frame;
        if (source.SmallText) frame = source.Encode(request.Manual, ttl, CancellationToken.None);
        else
        {
            using var work = new CancellationTokenSource();
            preparing = work;
            if (request.Manual) Feedback?.Invoke("Preparing clipboard…");
            try { frame = await Task.Run(() => source.Encode(request.Manual, ttl, work.Token)); }
            finally { preparing = null; }
            if (work.IsCancellationRequested) { TryRead(); return; }
        }

        if (!Allows(request.Manual) || State?.Ttl != ttl) { CancelRead(); return; }
        if (rendered != Sequence) { CancelRead(ClipboardReplaced); return; }
        if (frame == null) { CancelRead("No shareable clipboard item"); return; }
        pendingRead = null;
        if (request.RetryExpiry is long deadline)
        {
            if (deadline <= Now) return;
            frame = frame with { Expires = deadline };
        }
        if (!request.Manual && sent is { } previous && previous.Expires > Now && previous.Hash == frame.Hash) return;
        if (client.Send(frame))
        {
            sent = (frame.Hash!, frame.Expires!.Value);
            if (request.Manual) Feedback?.Invoke("Queued for reMarkable");
        }
        else if (request.Manual) Feedback?.Invoke("Couldn’t queue this item");
        else RetryAutomatic(rendered, frame.Expires!.Value);
    }

    // Wait on the current session's writer with only the sequence and original
    // deadline. New copies, manual sends and policy changes cancel the wait.
    private async void RetryAutomatic(uint sequence, long expires)
    {
        long remaining = expires * 1000 - DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
        if (remaining <= 0 || !Allows(false) || sequence != Sequence) return;
        pendingRead = (false, sequence, expires);
        using var wait = new CancellationTokenSource(TimeSpan.FromMilliseconds(remaining));
        preparing = wait;
        bool ready = false;
        try { ready = await client.WaitForSpaceAsync(wait.Token); }
        catch (OperationCanceledException) when (wait.IsCancellationRequested) { }
        finally { preparing = null; }
        if (!ready && pendingRead is { RetryExpiry: not null }) pendingRead = null;
        TryRead();
    }

    private bool TryClearOwned()
    {
        if (owned is not { } item) return true;
        try { return WindowsClipboard.ClearOwned(window.Handle, item.Id, item.Sequence); }
        catch (ClipboardBusyException) { return false; }
    }

    private void ClearOwned()
    {
        if (owned == null) return;
        clearRequested = !TryClearOwned();
        if (clearRequested) { ScheduleRetry(); return; }
        ForgetOwned();
    }

    private void ForgetOwned()
    {
        owned = null;
        clearRequested = false;
        expiry.Stop();
        ObserveChanges();
        ManualImageAvailable?.Invoke(false);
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
        if (preparing != null) return;
        if (retryDelay == 1500) CancelRead("Clipboard is busy. Try sending again.");
        else TryRead();
    }

    internal bool UpdateExpiry()
    {
        // A timer can resume with its old delay after sleep. Always use the item's wall-clock deadline.
        expiry.Stop();
        if (owned is not { } item) return false;
        long remaining = item.Expires * 1000 - DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
        if (remaining <= 0)
        {
            ClearOwned();
            return false;
        }
        expiry.Interval = (int)Math.Min(remaining, 3_600_000);
        expiry.Start();
        return true;
    }

    public void Dispose()
    {
        client.InvalidateTransfers();
        window.Listen(false);
        pendingWrite = null;
        pendingRead = null;
        preparing?.Cancel();
        expiry.Dispose();
        retry.Dispose();
        // GPUI gives quit handlers 200 ms including pipe and process teardown.
        // Recheck ownership on each attempt, with at most 70 ms of requested sleep.
        for (int delay = 10; !TryClearOwned() && delay <= 40; delay *= 2)
            Thread.Sleep(delay);
    }
}
