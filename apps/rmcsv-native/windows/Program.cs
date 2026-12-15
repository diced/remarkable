using System.Text;
using System.Text.Json;

namespace Rmcsv.Clipboard;

internal static class Program
{
    [STAThread]
    private static void Main(string[] args)
    {
        if (!Console.IsInputRedirected || !Console.IsOutputRedirected) return;
        if (args is ["--protect"])
        {
            // Wait for the desktop process to attach us to its kill-on-close job.
            Environment.ExitCode = 1;
            try
            {
                if (Console.OpenStandardInput().ReadByte() == 1 && Pairings.ProtectIdentity())
                    Environment.ExitCode = 0;
            }
            catch (Exception) { /* Report failure via the exit status, never a path or credential. */ }
            return;
        }
        ApplicationConfiguration.Initialize();
        using var ui = new WindowsFormsSynchronizationContext();
        SynchronizationContext.SetSynchronizationContext(ui);
        using var host = new ClipboardHost(ui);
        Application.ThreadException += (_, _) => host.Unavailable();
        new Thread(host.ReadCommands) { IsBackground = true }.Start();
        Application.Run(host);
    }
}

internal sealed class ClipboardHost(SynchronizationContext ui) : ApplicationContext
{
    private sealed record Command(string Action, bool Enabled = false, bool MenuBar = false,
        bool Ready = false, int Value = 0, uint? Version = null);

    private static readonly JsonSerializerOptions Json = new() { PropertyNamingPolicy = JsonNamingPolicy.CamelCase };
    private readonly StreamWriter output = new(Console.OpenStandardOutput(), new UTF8Encoding(false))
        { AutoFlush = true, NewLine = "\n" };
    private Mutex? instance;
    private ClipboardController? clipboard;
    private RmcsvTray? tray;
    private bool enabled, ready, trayReady, stopping, updateQueued;
    private string? reason, previous;

    internal void ReadCommands()
    {
        try
        {
            using var input = new StreamReader(Console.OpenStandardInput(), new UTF8Encoding(false, true));
            while (input.ReadLine() is { Length: <= 2048 } line)
            {
                var command = JsonSerializer.Deserialize<Command>(line, Json);
                if (command == null || command.Action == "stop") break;
                ui.Post(_ => Apply(command), null);
            }
        }
        catch (Exception ex) when (ex is IOException or JsonException or DecoderFallbackException) { }
        finally { ui.Post(_ => Stop(), null); }
    }

    private void Apply(Command command)
    {
        if (stopping) return;
        if (command.Action == "configure")
        {
            enabled = command.Enabled;
            ready = command.Ready;
            if (command.MenuBar) tray ??= new RmcsvTray(MenuAction);
            else { tray?.Dispose(); tray = null; }

            reason = null;
            if (!enabled) Disconnect();
            else if (clipboard == null) Connect();
            Publish();
        }
        else clipboard?.Perform(command.Action, command.Value, command.Version);
    }

    private void Connect()
    {
        instance = new Mutex(false, @"Local\sh.diced.rmcsv.clipboard", out bool first);
        if (!first)
        {
            instance.Dispose();
            instance = null;
            reason = "Clipboard is active in another instance of rmcsv.";
            return;
        }
        clipboard = new ClipboardController(ui);
        clipboard.Changed += ScheduleUpdate;
    }

    private void Disconnect()
    {
        if (clipboard != null)
        {
            clipboard.Changed -= ScheduleUpdate;
            clipboard.Dispose();
            clipboard = null;
            foreach (var form in Application.OpenForms.Cast<Form>().ToArray()) form.Close();
        }
        instance?.Dispose();
        instance = null;
    }

    internal void Unavailable()
    {
        if (stopping) return;
        Disconnect();
        reason = "Couldn’t start Clipboard. Check access to your Windows profile and choose Retry.";
        Publish();
    }

    private void MenuAction(string action)
    {
        if (stopping) return;
        if (action is "send" or "reconnect" or "pause" or "cancel")
        {
            uint? version = action == "send" ? WindowsClipboard.GetClipboardSequenceNumber() : null;
            clipboard?.Perform(action, 0, version);
        }
        else Write(JsonSerializer.Serialize(action));
    }

    private void ScheduleUpdate()
    {
        if (stopping || updateQueued) return;
        updateQueued = true;
        ui.Post(_ => { updateQueued = false; Publish(); }, null);
    }

    private void Publish()
    {
        if (stopping) return;
        var state = clipboard?.Snapshot();
        string message = JsonSerializer.Serialize(new { enabled, menuBar = tray != null, reason, state }, Json);
        if (previous != message || trayReady != ready)
        {
            tray?.Update(ready, reason, state);
            trayReady = ready;
        }
        if (previous == message) return;
        previous = message;
        Write(message);
    }

    private void Write(string line)
    {
        try { output.WriteLine(line); }
        catch (IOException) { Stop(); }
    }

    private void Stop()
    {
        if (stopping) return;
        stopping = true;
        // A native message box can keep a nested message loop alive after
        // ExitThread. Release the listener, TLS helper and tray before exit.
        try { Dispose(); }
        finally { Environment.Exit(0); }
    }

    protected override void Dispose(bool disposing)
    {
        if (disposing)
        {
            stopping = true;
            Disconnect();
            tray?.Dispose();
            tray = null;
            output.Dispose();
        }
        base.Dispose(disposing);
    }
}
