namespace Rmcsv.Clipboard;

internal sealed class RmcsvTray : IDisposable
{
    private readonly NotifyIcon icon = new();
    private readonly ContextMenuStrip menu = new() { RenderMode = ToolStripRenderMode.System, ShowImageMargin = false };
    private readonly ToolStripMenuItem share, status, send, reconnect, pause, cancel, clipboard;

    internal RmcsvTray(Action<string> dispatch)
    {
        ToolStripMenuItem Add(string title, string action) =>
            (ToolStripMenuItem)menu.Items.Add(title, null, (_, _) => dispatch(action));

        Add("Open rmcsv", "show");
        share = Add("Screen Share", "share");
        menu.Items.Add(new ToolStripSeparator());
        status = new ToolStripMenuItem { Enabled = false };
        menu.Items.Add(status);
        send = Add("Send clipboard", "send");
        reconnect = Add("Connect now", "reconnect");
        pause = Add("Pause sync", "pause");
        cancel = Add("Cancel", "cancel");
        clipboard = Add("Universal Clipboard…", "clipboard");
        menu.Items.Add(new ToolStripSeparator());
        Add("Settings…", "settings");
        Add("Quit rmcsv", "quit");

        icon.Icon = AppIcon();
        icon.ContextMenuStrip = menu;
        icon.MouseClick += (_, e) => { if (e.Button == MouseButtons.Left) dispatch("show"); };
    }

    private static Icon AppIcon()
    {
        foreach (string name in new[] { "rmcsv.exe", "rmcsv-native.exe" })
        {
            string path = Path.Combine(AppContext.BaseDirectory, name);
            if (File.Exists(path) && Icon.ExtractAssociatedIcon(path) is { } image) return image;
        }
        return (Icon)SystemIcons.Application.Clone();
    }

    private static string Heading(ClipboardState? state)
    {
        if (state == null) return "Clipboard unavailable";
        if (state.Feedback.Length != 0) return state.Feedback;
        if (state.Busy || state.Selected is not int index) return state.Status;
        string name = state.Devices[index];
        if (name.Length > 26) name = name[..18] + "…" + name[^7..];
        return $"{name} · {state.Status}";
    }

    internal void Update(bool ready, string? reason, ClipboardState? state)
    {
        bool paired = state?.Selected != null;
        bool busy = state?.Busy == true;
        bool paused = state?.Paused == true;
        bool connected = state?.Connected == true;
        share.Available = ready;
        status.Available = paired || busy || reason != null || !string.IsNullOrEmpty(state?.Feedback);
        status.Text = Heading(state);
        status.ToolTipText = reason ?? status.Text;
        send.Available = paired && !busy && connected;
        send.Enabled = state?.CanSend == true;
        reconnect.Available = paired && !busy && !connected;
        pause.Available = paired && !busy;
        pause.Text = connected
            ? (paused ? "Resume sync" : "Pause sync")
            : (paused ? "Resume when connected" : "Pause when connected");
        cancel.Available = busy;
        clipboard.Text = paired ? "Clipboard settings…" : "Universal Clipboard…";
        string title = status.Available ? $"rmcsv · {status.Text}" : "rmcsv";
        icon.Text = title[..Math.Min(63, title.Length)];
        icon.Visible = true;
    }

    public void Dispose()
    {
        icon.Visible = false;
        icon.Icon?.Dispose();
        icon.Dispose();
        menu.Dispose();
    }
}
