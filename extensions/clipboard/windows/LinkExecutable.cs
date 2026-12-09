using System.Security.Cryptography;

namespace RMClipboard;

internal static class LinkExecutable
{
    private static readonly Lazy<string> Digest = new(() =>
    {
        using var embedded = OpenResource();
        return Convert.ToHexStringLower(SHA256.HashData(embedded));
    });

    private static Stream OpenResource() =>
        typeof(LinkExecutable).Assembly.GetManifestResourceStream("RMClipboard.rmuc-link.exe")
        ?? throw new IOException("The clipboard connection helper is missing from this application.");

    internal static string GetPath()
    {
        string hash = Digest.Value;
        string directory = Path.Combine(UserStorage.Root, "Link-" + hash);
        UserStorage.SecureDirectory(directory);
        var executable = new FileInfo(Path.Combine(directory, "rmuc-link.exe"));
        using var embedded = OpenResource();
        if (executable.Exists)
        {
            UserStorage.SecureFile(executable);
            using var cached = executable.OpenRead();
            if (cached.Length == embedded.Length && Convert.ToHexStringLower(SHA256.HashData(cached)) == hash)
                return executable.FullName;
        }

        string stage = Path.Combine(directory, Guid.NewGuid().ToString("N") + ".tmp");
        try
        {
            using (var output = new FileStream(stage, FileMode.CreateNew, FileAccess.ReadWrite, FileShare.None))
            {
                embedded.CopyTo(output);
                output.Flush(flushToDisk: true);
                output.Position = 0;
                if (Convert.ToHexStringLower(SHA256.HashData(output)) != hash)
                    throw new IOException("Couldn’t verify the clipboard connection helper.");
            }
            UserStorage.SecureFile(new FileInfo(stage));
            File.Move(stage, executable.FullName, overwrite: true);
            return executable.FullName;
        }
        finally { File.Delete(stage); }
    }
}
