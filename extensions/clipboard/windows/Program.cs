namespace RMClipboard;

internal static class Program
{
    [STAThread]
    private static void Main()
    {
        using var instance = new Mutex(true, @"Local\org.rmuc.clipboard", out bool first);
        if (!first) return;
        ApplicationConfiguration.Initialize();
        using var ui = new WindowsFormsSynchronizationContext();
        SynchronizationContext.SetSynchronizationContext(ui);
        try
        {
            using var tray = new ClipboardTray(ui);
            Application.Run(tray);
        }
        catch (Exception)
        {
            MessageBox.Show("Couldn’t start the clipboard client. Check access to your Windows profile and restart the app.",
                "reMarkable Clipboard", MessageBoxButtons.OK, MessageBoxIcon.Error);
        }
    }
}
