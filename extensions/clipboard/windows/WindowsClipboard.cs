using System.Buffers.Binary;
using System.ComponentModel;
using System.Diagnostics;
using System.Drawing.Imaging;
using System.Runtime.InteropServices;
using System.Text;

namespace RMClipboard;

internal sealed class ClipboardBusyException : Exception { }

internal enum ClipboardWriteResult { Written, ClipboardChanged, Failed }

internal static class WindowsClipboard
{
    private const uint BitmapFormat = 2, Dib = 8, UnicodeText = 13, FileDrop = 15, DibV5 = 17;
    private static readonly uint Png = Format("PNG"), Url = Format("UniformResourceLocatorW");
    private static readonly uint Marker = Format("org.rmuc.message-id");
    private static readonly uint Exclude = Format("ExcludeClipboardContentFromMonitorProcessing"),
        History = Format("CanIncludeInClipboardHistory"), Cloud = Format("CanUploadToCloudClipboard");
    private static readonly string[] SensitiveNames = ["password", "bitwarden", "keepass", "dashlane",
        "agilebits", "strongbox", "keepersecurity", "sensitive", "concealed", "transient", "clipboard viewer ignore"];
    private const int SourceImageBytes = 128 * 1024 * 1024;

    private static uint Format(string name)
    {
        uint id = RegisterClipboardFormat(name);
        return id != 0 ? id : throw new Win32Exception();
    }

    private static bool SensitiveName(string name) =>
        SensitiveNames.Any(value => name.Contains(value, StringComparison.OrdinalIgnoreCase));

    private static bool IsPrivate()
    {
        if (IsClipboardFormatAvailable(FileDrop) || IsClipboardFormatAvailable(Marker) || IsClipboardFormatAvailable(Exclude))
            return true;
        foreach (uint format in new[] { History, Cloud })
        {
            if (!IsClipboardFormatAvailable(format)) continue;
            // GLOBAL allocations can be rounded up past the size of the DWORD.
            byte[]? flag = ReadBytes(format, 64);
            if (flag is not { Length: >= 4 } || BinaryPrimitives.ReadUInt32LittleEndian(flag) == 0) return true;
        }
        var name = new StringBuilder(256);
        for (uint id = EnumClipboardFormats(0); id != 0; id = EnumClipboardFormats(id))
        {
            if (id < 0xc000) continue;
            if (GetClipboardFormatName(id, name, name.Capacity) > 0 && SensitiveName(name.ToString())) return true;
        }
        GetWindowThreadProcessId(GetClipboardOwner(), out uint pid);
        if (pid != 0)
        {
            try
            {
                using var process = Process.GetProcessById((int)pid);
                if (SensitiveName(process.ProcessName)) return true;
            }
            catch (Exception e) when (e is ArgumentException or Win32Exception or InvalidOperationException) { }
        }
        return false;
    }

    private static byte[]? ReadBytes(uint format, int limit)
    {
        nint handle = GetClipboardData(format);
        if (handle == 0) return null;
        nuint size = GlobalSize(handle);
        if (size == 0 || size > (nuint)limit) return null;
        nint pointer = GlobalLock(handle);
        if (pointer == 0) return null;
        try
        {
            int length = (int)size;
            if (format == DibV5)
            {
                // Windows can synthesize a DIBV5 even when we will use CF_BITMAP.
                // Inspect its small header before making a private copy of the pixels.
                if (length < 124) return null;
                var header = new byte[124];
                Marshal.Copy(pointer, header, 0, header.Length);
                length = AlphaDibLength(header, length);
                if (length == 0) return null;
            }
            byte[] data = new byte[length];
            Marshal.Copy(pointer, data, 0, data.Length);
            return data;
        }
        finally { GlobalUnlock(handle); }
    }

    private static string? ReadString(uint format)
    {
        byte[]? data = ReadBytes(format, ClipData.MaxBytes * 2 + 16);
        if (data == null) return null;
        for (int offset = 0; offset + 1 < data.Length; offset += 2)
            if (data[offset] == 0 && data[offset + 1] == 0)
                return offset == 0 ? null : ClipData.Utf16.GetString(data, 0, offset);
        return null;
    }

    internal static ClipData? Read(nint window, uint sequence, out uint renderedSequence)
    {
        byte[]? png = null, dib = null;
        Bitmap? bitmap = null;
        if (!OpenClipboard(window)) throw new ClipboardBusyException();
        try
        {
            if (sequence != GetClipboardSequenceNumber() || IsPrivate()) return null;
            if (IsClipboardFormatAvailable(Png)) png = ReadBytes(Png, SourceImageBytes);
            if (png == null && IsClipboardFormatAvailable(DibV5))
                dib = ReadBytes(DibV5, SourceImageBytes);
            if (png == null && dib == null)
            {
                nint handle = GetClipboardData(BitmapFormat);
                if (handle != 0 && GetObject(handle, Marshal.SizeOf<BitmapInfo>(), out BitmapInfo info) != 0 &&
                    info.Width > 0 && info.Height > 0 && (long)info.Width * info.Height <= ClipData.MaxSourcePixels)
                    bitmap = Image.FromHbitmap(handle);
                else
                {
                    string? text = ReadString(Url);
                    bool url = text != null && ClipData.IsWebUrl(text);
                    if (!url) text = ReadString(UnicodeText);
                    if (string.IsNullOrEmpty(text) || ClipData.Utf8.GetByteCount(text) > ClipData.MaxBytes) return null;
                    return new(url ? "url" : "text", ClipData.Utf8.GetBytes(text));
                }
            }
        }
        finally
        {
            // A delayed clipboard format can advance the sequence the first time it is read.
            // Capture the rendered version while other applications still cannot replace it.
            renderedSequence = GetClipboardSequenceNumber();
            CloseClipboard();
        }

        using (bitmap)
        {
            if (bitmap != null) return ClipData.FitImage(bitmap);
            if (png != null)
            {
                using var stream = new MemoryStream(png, false);
                using var image = ClipData.DecodePng(stream, png, ClipData.MaxSourcePixels);
                return image == null ? null : ClipData.FitImage(image, png);
            }
            if (dib == null) return null;
            int width = BitConverter.ToInt32(dib, 4), height = BitConverter.ToInt32(dib, 8);
            int stride = checked(width * 4), rows = Math.Abs(height);
            var pin = GCHandle.Alloc(dib, GCHandleType.Pinned);
            try
            {
                nint firstRow = pin.AddrOfPinnedObject() + 124;
                if (height > 0) firstRow += (rows - 1) * stride;
                using var alpha = new Bitmap(width, rows, height > 0 ? -stride : stride, PixelFormat.Format32bppArgb, firstRow);
                return ClipData.FitImage(alpha);
            }
            finally { pin.Free(); }
        }
    }

    private static int AlphaDibLength(byte[] data, int available)
    {
        if (BitConverter.ToUInt32(data, 0) != 124) return 0;
        int width = BitConverter.ToInt32(data, 4), height = BitConverter.ToInt32(data, 8);
        long pixels = (long)width * Math.Abs((long)height);
        if (width <= 0 || height == 0 || pixels > ClipData.MaxSourcePixels) return 0;
        int length = 124 + (int)pixels * 4;
        return available >= length &&
            BitConverter.ToUInt16(data, 12) == 1 && BitConverter.ToUInt16(data, 14) == 32 &&
            BitConverter.ToUInt32(data, 16) is 3 or 6 && BitConverter.ToUInt32(data, 32) == 0 &&
            BitConverter.ToUInt32(data, 40) == 0xff0000 && BitConverter.ToUInt32(data, 44) == 0xff00 &&
            BitConverter.ToUInt32(data, 48) == 0xff && BitConverter.ToUInt32(data, 52) == 0xff000000 &&
            BitConverter.ToUInt32(data, 116) == 0 ? length : 0;
    }

    // Build every representation before replacing the user's current clipboard.
    internal static List<(uint Format, ArraySegment<byte> Data)>? Prepare(ClipData clip, string id)
    {
        var formats = new List<(uint, ArraySegment<byte>)> { (Marker, Encoding.ASCII.GetBytes(id)), (Exclude, new byte[4]) };
        if (clip.Kind == "png")
        {
            using var stream = new MemoryStream(clip.Bytes, false);
            using var image = ClipData.DecodePng(stream, clip.Bytes, ClipData.MaxPixels);
            if (image == null) return null;
            formats.Add((Png, clip.Bytes)); // Keep original alpha for PNG-aware apps.
            using var bitmap = new Bitmap(image.Width, image.Height, PixelFormat.Format24bppRgb);
            using (var graphics = Graphics.FromImage(bitmap))
            {
                graphics.Clear(Color.White);
                graphics.DrawImageUnscaled(image, 0, 0);
            }
            // Pre-size for the encoder's 14-byte file header, 40-byte info header and padded BGR rows.
            int stride = (bitmap.Width * 3 + 3) & ~3;
            using var bmp = new MemoryStream(54 + stride * bitmap.Height);
            bitmap.Save(bmp, ImageFormat.Bmp);
            formats.Add((Dib, new ArraySegment<byte>(bmp.GetBuffer(), 14, checked((int)bmp.Length) - 14)));
        }
        else
        {
            string text = ClipData.Utf8.GetString(clip.Bytes);
            if (text.Contains('\0') || (clip.Kind == "url" && !ClipData.IsWebUrl(text))) return null;
            byte[] wide = ClipData.Utf16.GetBytes(text + "\0");
            formats.Add((UnicodeText, wide));
            if (clip.Kind == "url") formats.Add((Url, wide));
        }
        return formats;
    }

    internal static ClipboardWriteResult Write(nint window, uint expectedSequence, List<(uint Format, ArraySegment<byte> Data)> formats)
    {
        if (!OpenClipboard(window)) throw new ClipboardBusyException();
        try
        {
            if (GetClipboardSequenceNumber() != expectedSequence) return ClipboardWriteResult.ClipboardChanged;
            if (!EmptyClipboard()) return ClipboardWriteResult.Failed;
            foreach (var (format, data) in formats)
            {
                nint handle = GlobalAlloc(0x42, (nuint)data.Count); // GMEM_MOVEABLE | GMEM_ZEROINIT
                nint pointer = handle == 0 ? 0 : GlobalLock(handle);
                if (pointer != 0)
                {
                    Marshal.Copy(data.Array!, data.Offset, pointer, data.Count);
                    GlobalUnlock(handle);
                    if (SetClipboardData(format, handle) != 0) continue; // The system now owns the handle.
                }
                if (handle != 0) GlobalFree(handle);
                EmptyClipboard();
                return ClipboardWriteResult.Failed;
            }
            return ClipboardWriteResult.Written;
        }
        finally { CloseClipboard(); }
    }

    internal static bool ClearOwned(nint window, string id, uint sequence)
    {
        if (!OpenClipboard(window)) throw new ClipboardBusyException();
        try
        {
            if (GetClipboardSequenceNumber() != sequence || GetClipboardOwner() != window) return true;
            byte[]? bytes = ReadBytes(Marker, 64);
            return bytes == null || !bytes.AsSpan().StartsWith(Encoding.ASCII.GetBytes(id)) || EmptyClipboard();
        }
        finally { CloseClipboard(); }
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct BitmapInfo { public int Type, Width, Height, Stride; public ushort Planes, Depth; public nint Bits; }

    [DllImport("user32", CharSet = CharSet.Unicode)] private static extern uint RegisterClipboardFormat(string name);
    [DllImport("user32", CharSet = CharSet.Unicode)] private static extern int GetClipboardFormatName(uint format, StringBuilder name, int capacity);
    [DllImport("user32")] private static extern uint EnumClipboardFormats(uint format);
    [DllImport("user32")] private static extern nint GetClipboardOwner();
    [DllImport("user32")] private static extern uint GetWindowThreadProcessId(nint window, out uint pid);
    [DllImport("user32")] internal static extern uint GetClipboardSequenceNumber();
    [DllImport("user32")] private static extern bool IsClipboardFormatAvailable(uint format);
    [DllImport("user32")] private static extern nint GetClipboardData(uint format);
    [DllImport("user32")] private static extern nint SetClipboardData(uint format, nint handle);
    [DllImport("user32")] private static extern bool OpenClipboard(nint window);
    [DllImport("user32")] private static extern bool EmptyClipboard();
    [DllImport("user32")] private static extern bool CloseClipboard();
    [DllImport("kernel32")] private static extern nint GlobalAlloc(uint flags, nuint size);
    [DllImport("kernel32")] private static extern nuint GlobalSize(nint handle);
    [DllImport("kernel32")] private static extern nint GlobalLock(nint handle);
    [DllImport("kernel32")] private static extern bool GlobalUnlock(nint handle);
    [DllImport("kernel32")] private static extern nint GlobalFree(nint handle);
    [DllImport("gdi32", EntryPoint = "GetObjectW")] private static extern int GetObject(nint handle, int size, out BitmapInfo info);
}
