using System.Runtime.InteropServices;

namespace Rmcsv.Clipboard;

internal sealed class ClipboardWindow : NativeWindow, IDisposable
{
    internal event Action? Changed;
    internal event Action<bool>? Power;
    internal bool Listening { get; private set; }

    internal ClipboardWindow()
    {
        // A hidden top-level window also receives suspend/resume broadcasts.
        CreateHandle(new CreateParams { Caption = "rmcsv clipboard listener" });
    }

    // The hidden window receives power events even with clipboard observation off.
    internal void Listen(bool enabled)
    {
        if (Listening == enabled) return;
        if (enabled) Listening = AddClipboardFormatListener(Handle);
        else if (RemoveClipboardFormatListener(Handle)) Listening = false;
    }

    protected override void WndProc(ref Message message)
    {
        if (message.Msg == 0x031d && Listening) Changed?.Invoke(); // WM_CLIPBOARDUPDATE
        if (message.Msg == 0x0218) // WM_POWERBROADCAST
        {
            if (message.WParam == 4) Power?.Invoke(true);
            if (message.WParam == 7 || message.WParam == 18) Power?.Invoke(false);
        }
        base.WndProc(ref message);
    }

    public void Dispose()
    {
        Listen(false);
        DestroyHandle();
    }

    [DllImport("user32", SetLastError = true)] private static extern bool AddClipboardFormatListener(nint window);
    [DllImport("user32")] private static extern bool RemoveClipboardFormatListener(nint window);
}
