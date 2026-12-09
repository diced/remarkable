using Microsoft.Win32;
using System.ComponentModel;
using System.Runtime.InteropServices;

namespace RMClipboard;

internal sealed class ClipboardTray : ApplicationContext
{
    private const string Title = "reMarkable Clipboard";
    private const string SettingsPath = @"Software\RMClipboard";
    private const string RunPath = @"Software\Microsoft\Windows\CurrentVersion\Run";
    private readonly NotifyIcon tray = new();
    private readonly ContextMenuStrip menu = new();
    private readonly ClipboardWindow window = new();
    private readonly TabletClient client;
    private readonly ClipboardSync sync;
    private readonly CancellationTokenSource lifetime = new();
    private string status = "Waiting for reMarkable";
    private string feedback = "";
    private Peer? selected;
    private bool busy, asleep, disposed;

    internal ClipboardTray(SynchronizationContext ui)
    {
        client = new TabletClient(ui);
        sync = new ClipboardSync(window.Handle, client);
        window.Changed += sync.ClipboardChanged;
        window.Power += OnPower;
        sync.Changed += UpdateStatus;
        sync.Feedback += message => { feedback = message; Tip(message); };
        sync.PauseIntentChanged += value =>
        {
            if (selected != null) Save("Pause-" + selected.Id, value?.ToString());
        };
        client.Received += sync.Receive;
        client.StatusChanged += message => { status = message; sync.Disconnected(); };

        tray.Icon = TrayIcon.Create();
        tray.ContextMenuStrip = menu;
        menu.Opening += (_, e) => { BuildMenu(); e.Cancel = false; };
        tray.Visible = true;
        string? id = Read("SelectedDeviceV2");
        Select(client.Peers.FirstOrDefault(p => p.Id == id) ?? client.Peers.FirstOrDefault());
    }

    private string Status => busy ? "Updating pairing…" : selected == null
        ? client.NeedsNewPairing ? "Pair again to use direct sync" : "No paired reMarkable"
        :
        sync.Paused ? "Synchronization paused" : sync.State is { Paired: true } state
            ? state.Tablet == true ? "Connected to reMarkable" : "Connected · waiting for tablet UI"
            : status;

    private void UpdateStatus()
    {
        string title = $"{Title} · {Status}";
        tray.Text = title[..Math.Min(63, title.Length)];
    }

    private void Tip(string text)
    {
        tray.ShowBalloonTip(2000, Title, text, ToolTipIcon.Info);
    }

    private void Select(Peer? peer)
    {
        bool different = selected?.Id != peer?.Id;
        selected = peer;
        feedback = "";
        Save("SelectedDeviceV2", peer?.Id);
        bool? pause = peer != null && bool.TryParse(Read("Pause-" + peer.Id), out bool value) ? value : null;
        if (different) sync.Select(pause);
        client.Connect(asleep ? null : peer);
        UpdateStatus();
    }

    private static ToolStripMenuItem Item(string title, Action? click = null, bool enabled = true, bool check = false)
    {
        var item = new ToolStripMenuItem(title) { Enabled = enabled, Checked = check };
        if (click != null) item.Click += (_, _) => click();
        return item;
    }

    private void BuildMenu()
    {
        while (menu.Items.Count != 0) menu.Items[0].Dispose();
        menu.Items.Add(Item(Status, enabled: false));
        if (feedback.Length > 0) menu.Items.Add(Item(feedback, enabled: false));
        menu.Items.Add(new ToolStripSeparator());
        menu.Items.Add(Item("Send to reMarkable", () => sync.Send(true), !busy && sync.Ready));
        menu.Items.Add(Item("Automatic sync", sync.ToggleAutomatic, !busy && sync.State != null, sync.Automatic));
        menu.Items.Add(Item("Pause synchronization", sync.TogglePause, !busy && selected != null, sync.Paused));

        var expiry = Item("Expire shared items after", enabled: !busy && sync.State != null);
        foreach (int seconds in new[] { 15, 30, 60, 120, 300, 900, 3600 })
        {
            string label = seconds < 60 ? $"{seconds} seconds" : $"{seconds / 60} min";
            expiry.DropDownItems.Add(Item(label, () => client.Send(new("settings") { Ttl = seconds }),
                check: sync.State?.Ttl == seconds));
        }
        menu.Items.Add(expiry);
        menu.Items.Add(new ToolStripSeparator());

        var devices = Item("Paired devices", enabled: !busy);
        foreach (var peer in client.Peers)
            devices.DropDownItems.Add(Item(peer.Host, () => { if (selected?.Id != peer.Id) Select(peer); }, check: selected?.Id == peer.Id));
        devices.DropDownItems.Add(Item("Pair reMarkable…", Pair));
        if (selected != null)
        {
            devices.DropDownItems.Add(Item("Connection address…", Address));
            devices.DropDownItems.Add(Item("Unpair selected device…", Unpair));
        }
        menu.Items.Add(devices);
        if (selected == null) menu.Items.Add(Item("Pair reMarkable…", Pair, !busy));
        menu.Items.Add(Item("Launch at sign-in", ToggleLogin, check: Read("RMClipboard", RunPath) != null));
        menu.Items.Add(Item("Quit", ExitThread));
    }

    private async void Pair()
    {
        if (busy) return;
        string? address = Prompt("Pair a reMarkable",
            "On your reMarkable, open PC sync → Pair PC. Enter the tablet’s Wi-Fi or Tailscale IP shown there, or a hostname this PC can resolve.",
            "", "Continue");
        if (string.IsNullOrWhiteSpace(address)) return;
        await ChangePairing(async token => await client.PairAsync(address, ConfirmCode, token),
            "Couldn’t pair. Check the tablet address and open pairing in its PC sync panel.");
    }

    private static bool ConfirmCode(string code, CancellationToken ct)
    {
        using var codeFont = new Font(SystemFonts.MessageBoxFont!.FontFamily, 22f);
        var digits = new Label { Text = code, AutoSize = true, Font = codeFont, Anchor = AnchorStyles.Left };
        using var form = CreateDialog("Verify pairing",
            "Compare this code with the one on your reMarkable. If they match, approve on both devices.",
            digits, new Button { Text = "Codes match" });
        form.ActiveControl = (Control?)form.CancelButton;
        var ui = SynchronizationContext.Current!;
        using var registration = ct.Register(() => ui.Post(_ => { if (!form.IsDisposed) form.Close(); }, null));
        return !ct.IsCancellationRequested && form.ShowDialog() == DialogResult.OK && !ct.IsCancellationRequested;
    }

    private async void Unpair()
    {
        if (busy || selected is not { } peer) return;
        if (MessageBox.Show($"Revoke this PC’s clipboard key on {peer.Host}?", Title,
            MessageBoxButtons.OKCancel, MessageBoxIcon.Question, MessageBoxDefaultButton.Button2) != DialogResult.OK) return;
        await ChangePairing(async token =>
        {
            try { await client.UnpairAsync(peer, token); }
            catch (Exception error) when (!token.IsCancellationRequested && error is IOException or UnauthorizedAccessException)
            {
                var choice = MessageBox.Show(
                    $"Couldn’t finish revoking pairing on {peer.Host}. Forget this tablet on this PC? " +
                    "You can revoke this PC in the tablet’s PC sync panel.",
                    Title, MessageBoxButtons.YesNo, MessageBoxIcon.Warning, MessageBoxDefaultButton.Button2);
                if (choice != DialogResult.Yes) throw new OperationCanceledException();
                client.Forget(peer);
            }
            Save("Pause-" + peer.Id, null);
            return client.Peers.FirstOrDefault();
        }, "Couldn’t remove this tablet. Check its connection and try again.");
    }

    private async Task ChangePairing(Func<CancellationToken, Task<Peer?>> change, string error)
    {
        busy = true;
        client.Connect(null);
        sync.Disconnected();
        UpdateStatus();
        Peer? next = selected;
        try { next = await change(lifetime.Token); }
        catch (OperationCanceledException) { }
        catch (PairingException e)
        {
            if (!disposed) MessageBox.Show(e.Message, Title, MessageBoxButtons.OK, MessageBoxIcon.Warning);
        }
        catch (Exception)
        {
            if (!disposed) MessageBox.Show(error, Title, MessageBoxButtons.OK, MessageBoxIcon.Warning);
        }
        if (disposed) return;
        busy = false;
        Select(next);
    }

    private void Address()
    {
        if (selected is not { } peer) return;
        string? address = Prompt("Connection address", "Leave blank for local discovery or enter a LAN or Tailscale hostname or IP address.",
            peer.ManualHost ?? "", "Save", allowBlank: true);
        if (address == null) return;
        try { Select(client.SetManualHost(peer, address.Length == 0 ? null : address)); }
        catch (PairingException e) { MessageBox.Show(e.Message, Title, MessageBoxButtons.OK, MessageBoxIcon.Warning); }
        catch (Exception) { MessageBox.Show("Couldn’t save the address. Enter a hostname or an IP address.", Title); }
    }

    private void OnPower(bool suspend)
    {
        if (suspend == asleep) return;
        asleep = suspend;
        sync.Disconnected();
        if (!suspend) sync.Wake();
        client.Connect(asleep || busy ? null : selected);
    }

    private static Form CreateDialog(string title, string description, Control field, Button ok)
    {
        var form = new Form
        {
            Text = title, StartPosition = FormStartPosition.CenterScreen,
            AutoScaleDimensions = new SizeF(96, 96), AutoScaleMode = AutoScaleMode.Dpi,
            AutoSize = true, AutoSizeMode = AutoSizeMode.GrowAndShrink,
            FormBorderStyle = FormBorderStyle.FixedDialog, MinimizeBox = false, MaximizeBox = false
        };
        var layout = new TableLayoutPanel
        {
            AutoSize = true, AutoSizeMode = AutoSizeMode.GrowAndShrink, Dock = DockStyle.Fill,
            Padding = new Padding(16), ColumnCount = 1, RowCount = 3
        };
        layout.ColumnStyles.Add(new ColumnStyle(SizeType.AutoSize));
        var instructions = new Label
        {
            Text = description, UseMnemonic = false, AutoSize = true,
            MinimumSize = new Size(400, 0), MaximumSize = new Size(400, 0),
            Margin = new Padding(0, 0, 0, 12)
        };
        layout.Controls.Add(instructions, 0, 0);
        field.Margin = new Padding(0, 0, 0, 16);
        layout.Controls.Add(field, 0, 1);

        var buttons = new FlowLayoutPanel
        {
            AutoSize = true, AutoSizeMode = AutoSizeMode.GrowAndShrink,
            WrapContents = false, Anchor = AnchorStyles.Right, Margin = Padding.Empty
        };
        ok.AutoSize = true;
        ok.DialogResult = DialogResult.OK;
        var cancel = new Button { Text = "Cancel", AutoSize = true, DialogResult = DialogResult.Cancel };
        buttons.Controls.Add(ok);
        buttons.Controls.Add(cancel);
        layout.Controls.Add(buttons, 0, 2);
        form.Controls.Add(layout);
        form.CancelButton = cancel;
        return form;
    }

    private static string? Prompt(string title, string description, string value, string action, bool allowBlank = false)
    {
        var input = new TextBox
        {
            Text = value, PlaceholderText = "Tablet IP address or hostname",
            Anchor = AnchorStyles.Left | AnchorStyles.Right
        };
        var ok = new Button { Text = action, Enabled = allowBlank || !string.IsNullOrWhiteSpace(value) };
        using var form = CreateDialog(title, description, input, ok);
        input.TextChanged += (_, _) => ok.Enabled = allowBlank || !string.IsNullOrWhiteSpace(input.Text);
        form.AcceptButton = ok;
        form.ActiveControl = input;
        return form.ShowDialog() == DialogResult.OK ? input.Text.Trim() : null;
    }

    private static string? Read(string name, string path = SettingsPath)
    {
        using var key = Registry.CurrentUser.OpenSubKey(path);
        return key?.GetValue(name) as string;
    }

    private static void Save(string name, string? value, string path = SettingsPath)
    {
        using var key = Registry.CurrentUser.CreateSubKey(path);
        if (value == null) key.DeleteValue(name, false);
        else key.SetValue(name, value);
    }

    private static void ToggleLogin()
    {
        try
        {
            string command = "\"" + (Environment.ProcessPath ?? throw new InvalidOperationException()) + "\"";
            Save("RMClipboard", Read("RMClipboard", RunPath) == null ? command : null, RunPath);
        }
        catch (Exception) { MessageBox.Show("Windows could not update the startup entry for this user.", Title); }
    }

    protected override void Dispose(bool disposing)
    {
        if (disposing && !disposed)
        {
            disposed = true;
            lifetime.Cancel();
            client.Dispose();
            sync.Dispose();
            window.Dispose();
            tray.Visible = false;
            var icon = tray.Icon;
            tray.Dispose();
            icon?.Dispose();
            menu.Dispose();
            lifetime.Dispose();
        }
        base.Dispose(disposing);
    }
}

internal sealed class ClipboardWindow : NativeWindow, IDisposable
{
    internal event Action? Changed;
    internal event Action<bool>? Power;
    internal ClipboardWindow()
    {
        // A hidden top-level window also receives suspend/resume broadcasts.
        CreateHandle(new CreateParams { Caption = "RMClipboard listener" });
        if (!AddClipboardFormatListener(Handle)) throw new Win32Exception();
    }
    protected override void WndProc(ref Message message)
    {
        if (message.Msg == 0x031d) Changed?.Invoke(); // WM_CLIPBOARDUPDATE
        if (message.Msg == 0x0218) // WM_POWERBROADCAST
        {
            if (message.WParam == 4) Power?.Invoke(true);
            if (message.WParam == 7 || message.WParam == 18) Power?.Invoke(false);
        }
        base.WndProc(ref message);
    }
    public void Dispose()
    {
        RemoveClipboardFormatListener(Handle);
        DestroyHandle();
    }

    [DllImport("user32", SetLastError = true)] private static extern bool AddClipboardFormatListener(nint window);
    [DllImport("user32")] private static extern bool RemoveClipboardFormatListener(nint window);
}

internal static class TrayIcon
{
    internal static Icon Create()
    {
        using var surface = new Bitmap(32, 32);
        using var graphics = Graphics.FromImage(surface);
        graphics.SmoothingMode = System.Drawing.Drawing2D.SmoothingMode.AntiAlias;
        using var outline = new Pen(Color.FromArgb(32, 32, 32), 2);
        graphics.FillRectangle(Brushes.White, 5, 5, 22, 24);
        graphics.DrawRectangle(outline, 5, 5, 22, 24);
        graphics.FillRectangle(Brushes.White, 11, 3, 10, 5);
        graphics.DrawRectangle(outline, 11, 3, 10, 5);
        graphics.DrawLine(outline, 10, 15, 22, 15);
        graphics.DrawLine(outline, 10, 21, 19, 21);
        nint handle = surface.GetHicon();
        try
        {
            using var borrowed = Icon.FromHandle(handle);
            return (Icon)borrowed.Clone();
        }
        finally { DestroyIcon(handle); }
    }
    [DllImport("user32")] private static extern bool DestroyIcon(nint icon);
}
