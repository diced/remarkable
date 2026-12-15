using System.Buffers.Binary;
using System.Drawing.Drawing2D;
using System.Drawing.Imaging;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;

namespace Rmcsv.Clipboard;

internal sealed record Delivery(WireFrame Frame, FrameStart Start, List<(uint Format, ArraySegment<byte> Data)>? Formats = null)
{
    internal static Delivery? Prepare(WireFrame frame, FrameStart start, int consentVersion)
    {
        if (frame.Op != "item") return new(frame, start);
        if (ClipData.FromFrame(frame, DateTimeOffset.UtcNow.ToUnixTimeSeconds()) is not { } clip) return null;
        // Retain only the representations needed by a pending Windows write.
        frame = frame with { Data = null };
        if (start.ConsentVersion != consentVersion) return new(frame, start);
        try { return new(frame, start, WindowsClipboard.Prepare(clip, frame.Id!)); }
        catch (Exception e) when (ClipData.Unsupported(e)) { return new(frame, start); }
    }
}

internal sealed record ClipData(string Kind, byte[] Bytes)
{
    internal const int MaxBytes = 8 * 1024 * 1024;
    internal const int MaxPixels = 8_000_000;
    internal const int MaxSourcePixels = 32_000_000;
    internal static readonly UnicodeEncoding Utf16 = new(false, false, true);
    internal static readonly UTF8Encoding Utf8 = new(false, true);

    internal static bool IsWebUrl(string value) =>
        value.Trim() == value && Uri.TryCreate(value, UriKind.Absolute, out var url) &&
        (url.Scheme == Uri.UriSchemeHttp || url.Scheme == Uri.UriSchemeHttps) && url.Host.Length > 0;

    private string Digest()
    {
        using var sha = IncrementalHash.CreateHash(HashAlgorithmName.SHA256);
        sha.AppendData(Encoding.ASCII.GetBytes(Kind));
        sha.AppendData([0]);
        sha.AppendData(Bytes);
        return Convert.ToHexStringLower(sha.GetHashAndReset());
    }

    internal WireFrame CreateFrame(bool manual, int ttl) => new("item")
    {
        Kind = Kind, Data = Bytes, Id = Guid.NewGuid().ToString("D"), Hash = Digest(),
        Expires = DateTimeOffset.UtcNow.ToUnixTimeSeconds() + ttl, Manual = manual
    };

    internal static ClipData? FromFrame(WireFrame frame, long now)
    {
        if (frame.Kind is not ("text" or "url" or "png") || frame.Data is not { Length: > 0 and <= MaxBytes } ||
            !Guid.TryParseExact(frame.Id, "D", out var id) || id.ToString("D") != frame.Id ||
            frame.Expires is not long expires || expires <= now || expires > now + 3600) return null;
        var clip = new ClipData(frame.Kind, frame.Data);
        return frame.Hash == clip.Digest() ? clip : null;
    }

    // Check dimensions before GDI+ allocates pixels. Go's wire limit also applies to the decoded image.
    internal static Image? DecodePng(MemoryStream source, ReadOnlySpan<byte> bytes, int maxPixels)
    {
        ReadOnlySpan<byte> signature = [137, 80, 78, 71, 13, 10, 26, 10];
        if (bytes.Length < 33 || !bytes[..8].SequenceEqual(signature) ||
            BinaryPrimitives.ReadUInt32BigEndian(bytes[8..]) != 13 || !bytes.Slice(12, 4).SequenceEqual("IHDR"u8)) return null;
        uint width = BinaryPrimitives.ReadUInt32BigEndian(bytes[16..]);
        uint height = BinaryPrimitives.ReadUInt32BigEndian(bytes[20..]);
        if (width == 0 || height == 0 || (ulong)width * height > (uint)maxPixels) return null;
        var image = Image.FromStream(source, false, true);
        if (image.RawFormat.Guid == ImageFormat.Png.Guid && image.Width == width && image.Height == height) return image;
        image.Dispose();
        return null;
    }

    internal static ClipData? FitImage(Image image, CancellationToken ct, byte[]? original = null)
    {
        long pixels = (long)image.Width * image.Height;
        if (pixels > MaxSourcePixels) return null;
        if (pixels <= MaxPixels && original is { Length: <= MaxBytes }) return new("png", original);
        double scale = Math.Min(1, Math.Sqrt((double)MaxPixels / pixels));
        using var output = new MemoryStream();
        while (!ct.IsCancellationRequested)
        {
            int width = Math.Clamp((int)(image.Width * scale), 1, MaxPixels);
            int height = Math.Clamp((int)(image.Height * scale), 1, MaxPixels / width);
            output.SetLength(0);
            if (scale == 1 && original == null)
            {
                // A Windows bitmap that already fits needs no second full-size surface.
                image.Save(output, ImageFormat.Png);
            }
            else
            {
                using var resized = new Bitmap(width, height, PixelFormat.Format32bppArgb);
                using (var graphics = Graphics.FromImage(resized))
                {
                    graphics.CompositingMode = CompositingMode.SourceCopy;
                    graphics.InterpolationMode = InterpolationMode.HighQualityBicubic;
                    graphics.DrawImage(image, new Rectangle(0, 0, width, height));
                }
                if (ct.IsCancellationRequested) return null;
                resized.Save(output, ImageFormat.Png);
            }
            if (ct.IsCancellationRequested) return null;
            if (output.Length <= MaxBytes) return new("png", output.ToArray());
            if (width == 1 && height == 1) return null;
            scale *= 0.75;
        }
        return null;
    }

    internal static bool Unsupported(Exception error) =>
        error is ArgumentException or ExternalException or OutOfMemoryException or InvalidDataException;
}
