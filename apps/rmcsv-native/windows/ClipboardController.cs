using Microsoft.Win32;

namespace Rmcsv.Clipboard;

// This is the entire clipboard state visible to the GPUI process. The
// pairing keys and clipboard payloads stay in the clipboard client.
internal sealed record ClipboardState(
    string Status, string Feedback, string[] Devices, int? Selected, bool Connected,
    bool CanSend, bool Busy, bool Automatic, bool Paused, int? Ttl);

internal sealed class ClipboardController : IDisposable
{
    private const string Title = "rmcsv Clipboard";
    private const string SettingsPath = @"Software\rmcsv\Clipboard";
    private readonly System.Windows.Forms.Timer feedbackTimer = new() { Interval = 10_000 };
    private readonly ClipboardWindow window;
    private readonly TabletClient client;
    private readonly ClipboardSync sync;
    private readonly CancellationTokenSource lifetime = new();
    private CancellationTokenSource? operation;
    private string status = "Waiting for reMarkable";
    private string feedback = "";
    private Peer? selected;
    private string[] deviceNames = [];
    private int? selectedIndex;
    private bool asleep, disposed, dispatching;
    private bool Busy => operation != null;
    internal event Action? Changed;

    internal ClipboardController(SynchronizationContext ui)
    {
        client = new TabletClient(ui);
        window = new ClipboardWindow();
        sync = new ClipboardSync(window, client);
        feedbackTimer.Tick += (_, _) => ClearFeedback();
        window.Changed += sync.ClipboardChanged;
        window.Power += OnPower;
        sync.Changed += UpdateStatus;
        sync.Feedback += ShowFeedback;
        sync.ManualImageAvailable += available =>
        {
            const string hint = "Image copied · Ctrl+V to paste";
            if (available) ShowFeedback(hint);
            else if (feedback == hint) ClearFeedback();
        };
        sync.PauseIntentChanged += value =>
        {
            if (selected != null) Save("Pause-" + selected.Id, value?.ToString());
        };
        sync.DisableAutoChanged += pending =>
        {
            if (selected != null) Save("DisableAuto-" + selected.Id, pending ? "1" : null);
        };
        sync.AutomaticConsentChanged += enabled =>
        {
            if (selected != null) Save("Automatic-" + selected.Id, enabled ? "1" : null);
        };
        client.Received += sync.Receive;
        client.StatusChanged += message =>
        {
            if (!Busy) status = message;
            sync.Disconnected();
        };

        try
        {
            string? id = Read("SelectedDevice");
            Select(client.Peers.FirstOrDefault(p => p.Id == id) ?? client.Peers.FirstOrDefault());
        }
        catch
        {
            Dispose();
            throw;
        }
    }

    private string Status
    {
        get
        {
            if (Busy) return status;
            if (selected == null) return "No paired reMarkable";
            if (sync.State is not { Paired: true } state || !client.IsConnected)
                return sync.Paused ? "Paused · waiting for tablet" : status;
            if (sync.PendingPause is bool requested && requested != state.Paused)
                return requested ? "Pausing synchronization…" : "Resuming synchronization…";
            if (sync.Paused) return "Synchronization paused";
            if (sync.AutomaticSelection && !sync.Automatic) return "Enabling automatic sync…";
            if (sync.Automatic && !window.Listening)
                return "Clipboard listener unavailable. Turn Clipboard off and on.";
            if (state.Tablet != true) return "Connected · waiting for tablet";
            return sync.Automatic ? "Connected · automatic sync" : "Connected to reMarkable";
        }
    }

    internal ClipboardState Snapshot() =>
        new(Status, feedback, deviceNames, selectedIndex, !Busy && sync.State != null && client.IsConnected,
            !Busy && sync.Ready, Busy, sync.AutomaticSelection, sync.Paused, sync.State?.Ttl);

    // Labels only change when pairing, editing an address or switching tablets.
    private void UpdateDevices()
    {
        deviceNames = client.Peers.Select(p => p.ManualHost ?? p.Host).ToArray();
        selectedIndex = null;
        foreach (var group in Enumerable.Range(0, deviceNames.Length).GroupBy(i => deviceNames[i]))
        {
            bool duplicate = group.Count() > 1;
            foreach (int i in group)
            {
                if (duplicate) deviceNames[i] += $" · {i + 1}";
                if (client.Peers[i].Id == selected?.Id) selectedIndex = i;
            }
        }
    }

    internal void Perform(string action, int value, uint? version)
    {
        if (disposed || asleep) return;
        if (action == "cancel") { operation?.Cancel(); return; }
        // Native prompts run nested message loops on this same thread.
        if (Busy || dispatching) return;
        dispatching = true;
        try
        {
            switch (action)
            {
                case "send" when version.HasValue: sync.Send(true, version); break;
                case "reconnect" when selected != null && !client.IsConnected:
                    client.Connect(selected);
                    break;
                case "pause" when selected != null: sync.TogglePause(); break;
                case "automatic" when selected != null && sync.State != null:
                    sync.ToggleAutomatic();
                    break;
                case "ttl" when sync.State != null && value is 15 or 30 or 60 or 120 or 300 or 900 or 3600:
                    if (!client.Send(new("settings") { Ttl = value })) ShowFeedback("Couldn’t change the expiry time.");
                    break;
                case "select" when value >= 0 && value < client.Peers.Count:
                    var peer = client.Peers[value];
                    if (peer.Id != selected?.Id) Select(peer);
                    break;
                case "pair": Pair(); break;
                case "unpair": Unpair(); break;
                case "address": Address(); break;
            }
        }
        finally { dispatching = false; }
    }

    private void UpdateStatus()
    {
        if (Busy || sync.State == null || !client.IsConnected || sync.Paused)
        {
            feedbackTimer.Stop();
            feedback = "";
        }
        Changed?.Invoke();
    }

    private void ShowFeedback(string text)
    {
        feedback = text;
        feedbackTimer.Stop();
        feedbackTimer.Start();
        Changed?.Invoke();
    }

    private void ClearFeedback()
    {
        feedbackTimer.Stop();
        feedback = "";
        Changed?.Invoke();
    }

    private void Select(Peer? peer)
    {
        bool different = selected?.Id != peer?.Id;
        selected = peer;
        UpdateDevices();
        Save("SelectedDevice", peer?.Id);
        bool? pendingPause = peer != null && bool.TryParse(Read("Pause-" + peer.Id), out bool value) ? value : null;
        bool disableAuto = peer != null && Read("DisableAuto-" + peer.Id) == "1";
        sync.AutomaticConsent = !disableAuto && peer != null && Read("Automatic-" + peer.Id) == "1";
        if (different) sync.Select(pendingPause, disableAuto);
        client.Connect(asleep ? null : peer);
        UpdateStatus();
    }

    private async void Pair()
    {
        string? address = PairingDialogs.Prompt("Pair a reMarkable",
            "Open PC sync → Pair PC on your reMarkable.\nEnter its Wi-Fi IP, Tailscale IP or hostname.",
            "", "Continue");
        if (string.IsNullOrWhiteSpace(address)) return;
        await ChangePairing("Connecting to reMarkable…", async token =>
        {
            var peer = await client.PairAsync(address, ConfirmPairing, token);
            Save("Automatic-" + peer.Id, null);
            return peer;
        },
            "Couldn’t pair. Check the tablet address and open pairing in its PC sync panel.");
    }

    private bool ConfirmPairing(string code, CancellationToken token)
    {
        status = "Compare the pairing codes";
        Changed?.Invoke();
        if (!PairingDialogs.ConfirmCode(code, token)) return false;
        status = "Waiting for tablet approval…";
        Changed?.Invoke();
        return true;
    }

    private async void Unpair()
    {
        if (selected is not { } peer) return;
        string address = peer.ManualHost ?? peer.Host;
        if (MessageBox.Show($"Revoke this PC’s clipboard key on {address}?", Title,
            MessageBoxButtons.OKCancel, MessageBoxIcon.Question, MessageBoxDefaultButton.Button2) != DialogResult.OK) return;
        await ChangePairing("Unpairing reMarkable…", async token =>
        {
            try { await client.UnpairAsync(peer, token); }
            catch (Exception error) when (!token.IsCancellationRequested && error is IOException or UnauthorizedAccessException)
            {
                if (!PairingDialogs.ConfirmForget(address, token)) throw new OperationCanceledException(token);
                client.Forget(peer);
            }
            Save("Pause-" + peer.Id, null);
            Save("DisableAuto-" + peer.Id, null);
            Save("Automatic-" + peer.Id, null);
            return client.Peers.FirstOrDefault();
        }, "Couldn’t remove this tablet. Check its connection and try again.");
    }

    private async Task ChangePairing(string progress, Func<CancellationToken, Task<Peer?>> change, string error)
    {
        if (disposed || asleep) return;
        status = progress;
        using var request = CancellationTokenSource.CreateLinkedTokenSource(lifetime.Token);
        operation = request;
        client.Connect(null);
        Peer? next = selected;
        try { next = await change(request.Token); }
        catch (Exception) when (request.IsCancellationRequested) { }
        catch (OperationCanceledException) { }
        catch (PairingException e)
        {
            if (!disposed) MessageBox.Show(e.Message, Title, MessageBoxButtons.OK, MessageBoxIcon.Warning);
        }
        catch (Exception)
        {
            if (!disposed) MessageBox.Show(error, Title, MessageBoxButtons.OK, MessageBoxIcon.Warning);
        }
        operation = null;
        if (disposed) return;
        Select(next);
    }

    private void Address()
    {
        if (selected is not { } peer) return;
        string? address = PairingDialogs.Prompt("Connection address", "Enter the tablet’s hostname or IP address.\nLeave blank for automatic discovery.",
            peer.ManualHost ?? "", "Save", allowBlank: true);
        if (disposed || address == null || address.Equals(peer.ManualHost ?? "", StringComparison.OrdinalIgnoreCase)) return;
        try { Select(client.SetManualHost(peer, address.Length == 0 ? null : address)); }
        catch (PairingException e) { MessageBox.Show(e.Message, Title, MessageBoxButtons.OK, MessageBoxIcon.Warning); }
        catch (Exception) { MessageBox.Show("Couldn’t save the address. Enter a hostname or an IP address.", Title); }
    }

    private void OnPower(bool suspend)
    {
        if (suspend == asleep) return;
        asleep = suspend;
        if (suspend) operation?.Cancel();
        else sync.UpdateExpiry();
        client.Connect(asleep || Busy ? null : selected);
    }

    private static string? Read(string name)
    {
        using var key = Registry.CurrentUser.OpenSubKey(SettingsPath);
        return key?.GetValue(name) as string;
    }

    private static void Save(string name, string? value)
    {
        using var key = Registry.CurrentUser.CreateSubKey(SettingsPath);
        if (value == null) key.DeleteValue(name, false);
        else key.SetValue(name, value);
    }

    public void Dispose()
    {
        if (disposed) return;
        disposed = true;
        // Stop transfers and clear our clipboard item while the listener window
        // still owns it, before canceling the transport can block on process exit.
        sync.Dispose();
        lifetime.Cancel();
        client.Dispose();
        window.Dispose();
        feedbackTimer.Dispose();
        lifetime.Dispose();
    }
}
