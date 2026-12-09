using System.ComponentModel;
using System.Diagnostics;
using System.Net;
using System.Net.NetworkInformation;
using System.Text;
using System.Text.Json;
using System.Text.Json.Serialization;

namespace RMClipboard;

internal sealed record Peer(string Host, string Pin, string? ManualHost = null)
{
    [JsonIgnore] public string Id => Pin;
    [JsonIgnore] public string ServiceId => Pin[..12];
}

// Only project-authored messages belong in user-visible pairing failures.
internal sealed class PairingException(string message) : IOException(message) { }

internal sealed class Pairings
{
    private static readonly string DirectoryPath = Path.Combine(UserStorage.Root, "Pairing-v2");
    private static readonly string ListPath = Path.Combine(DirectoryPath, "devices.json");
    private static readonly UTF8Encoding Utf8 = new(false);
    private static readonly JsonSerializerOptions WireJson = new() { PropertyNamingPolicy = JsonNamingPolicy.CamelCase };
    private sealed record Reply(string Op, string? Code, string? Pin);

    internal IReadOnlyList<Peer> Peers { get; private set; }
    internal bool NeedsNewPairing => Peers.Count == 0 && !File.Exists(ListPath) &&
        File.Exists(Path.Combine(UserStorage.Root, "Pairing", "devices.json"));

    internal Pairings()
    {
        if (Directory.Exists(DirectoryPath)) UserStorage.SecureDirectory(DirectoryPath);
        Peers = File.Exists(ListPath)
            ? JsonSerializer.Deserialize<Peer[]>(File.ReadAllBytes(ListPath)) ?? throw new InvalidDataException("Unreadable device list.")
            : [];
        if (Peers.Any(p => p == null || !ValidHost(p.Host) || !ValidPin(p.Pin) ||
            p.ManualHost is not null && !ValidHost(p.ManualHost)) ||
            Peers.Select(p => p.Pin).Distinct(StringComparer.Ordinal).Count() != Peers.Count)
            throw new InvalidDataException("Invalid saved device.");
    }

    internal static bool ValidHost(string? host)
    {
        if (string.IsNullOrEmpty(host) || host.Length > 253) return false;
        if (host.Contains(':'))
            return host.All(c => char.IsAsciiHexDigit(c) || c is ':' or '.' or '%') && IPAddress.TryParse(host, out _);
        return char.IsAsciiLetterOrDigit(host[0]) && host.All(c => char.IsAsciiLetterOrDigit(c) || c is '.' or '-' or '_');
    }

    private static bool ValidPin(string? pin) => pin is { Length: 64 } && pin.All(char.IsAsciiHexDigitLower);

    private static void ValidateTabletHost(string host)
    {
        if (!ValidHost(host)) throw new PairingException("Enter the reMarkable’s LAN or Tailscale hostname or IP address.");
        string name = host.TrimEnd('.');
        bool matchesPc = string.Equals(name, "localhost", StringComparison.OrdinalIgnoreCase) ||
            name.EndsWith(".localhost", StringComparison.OrdinalIgnoreCase) ||
            string.Equals(name, Environment.MachineName, StringComparison.OrdinalIgnoreCase) ||
            string.Equals(name, Environment.MachineName + ".local", StringComparison.OrdinalIgnoreCase);
        if (IPAddress.TryParse(host, out var address))
        {
            if (address.IsIPv4MappedToIPv6) address = address.MapToIPv4();
            matchesPc = IPAddress.IsLoopback(address) || address.Equals(IPAddress.Any) || address.Equals(IPAddress.IPv6Any) ||
                NetworkInterface.GetAllNetworkInterfaces().SelectMany(adapter => adapter.GetIPProperties().UnicastAddresses)
                    .Any(entry => address.Equals(entry.Address));
        }
        if (matchesPc)
            throw new PairingException("That address belongs to this PC. Enter your reMarkable’s Wi-Fi address or its address from the Tailscale device list.");
    }

    private static Process Start(string operation, string host, int port, string? pin = null)
    {
        var info = new ProcessStartInfo(LinkExecutable.GetPath())
        {
            UseShellExecute = false, CreateNoWindow = true, WorkingDirectory = DirectoryPath,
            RedirectStandardInput = true, RedirectStandardOutput = true, RedirectStandardError = true,
            StandardInputEncoding = Utf8, StandardOutputEncoding = Utf8
        };
        string[] arguments = [operation, "--host", host, "--port", port.ToString(System.Globalization.CultureInfo.InvariantCulture),
            "--state", DirectoryPath];
        foreach (string value in arguments) info.ArgumentList.Add(value);
        if (pin != null)
        {
            info.ArgumentList.Add("--pin");
            info.ArgumentList.Add(pin);
        }
        try { return Process.Start(info) ?? throw new PairingException("Couldn’t start the clipboard connection."); }
        catch (Win32Exception) { throw new PairingException("Couldn’t start the clipboard connection helper."); }
    }

    internal static Process Connect(Peer peer, string host, int port) => Start("sync", host, port, peer.Pin);

    internal static void Kill(Process process)
    {
        try { if (!process.HasExited) process.Kill(entireProcessTree: true); }
        catch (InvalidOperationException) { }
        catch (Win32Exception) { }
    }

    private static async Task<Reply> ReadReplyAsync(Process process, string expected, CancellationToken ct)
    {
        // These are small local helper messages. Clipboard frames use the separately bounded data reader.
        string? line = await process.StandardOutput.ReadLineAsync(ct);
        if (line == null) throw new PairingException("Connection closed. Open pairing in the tablet’s PC sync panel and try again.");
        if (line.Length > 512) throw new InvalidDataException("Invalid pairing message.");
        var reply = JsonSerializer.Deserialize<Reply>(line, WireJson);
        if (reply?.Op != expected || !ValidPin(reply.Pin)) throw new InvalidDataException("Invalid pairing response.");
        return reply;
    }

    private void Save(IReadOnlyList<Peer> peers)
    {
        string temporary = ListPath + "." + Guid.NewGuid().ToString("N");
        try
        {
            File.WriteAllBytes(temporary, JsonSerializer.SerializeToUtf8Bytes(peers));
            File.Move(temporary, ListPath, overwrite: true);
            Peers = peers;
        }
        finally { File.Delete(temporary); }
    }

    internal async Task<Peer> PairAsync(string host, int port, Func<string, CancellationToken, bool> confirm, CancellationToken ct)
    {
        host = host.Trim();
        ValidateTabletHost(host);
        UserStorage.SecureDirectory(DirectoryPath);
        using var deadline = CancellationTokenSource.CreateLinkedTokenSource(ct);
        deadline.CancelAfter(TimeSpan.FromMinutes(2));
        var token = deadline.Token;
        using var process = Start("pair", host, port);
        using var stop = token.Register(() => Kill(process));
        var stderr = process.StandardError.BaseStream.CopyToAsync(Stream.Null);
        bool approved = false;
        try
        {
            var request = await ReadReplyAsync(process, "verify", token);
            if (request.Code is not { Length: 8 } code || !code.All(char.IsAsciiDigit))
                throw new InvalidDataException("Invalid verification code.");
            if (!confirm(code, token)) throw new OperationCanceledException();
            token.ThrowIfCancellationRequested();
            var existing = Peers.FirstOrDefault(p => p.Pin == request.Pin);
            var peer = existing == null ? new Peer(host, request.Pin!) : existing with { Host = host };
            var next = Peers.Where(p => p.Id != peer.Id).Append(peer).ToArray();
            // Stage the user-verified profile while the tablet is still waiting for our consent.
            string stage = ListPath + "." + Guid.NewGuid().ToString("N");
            try
            {
                File.WriteAllBytes(stage, JsonSerializer.SerializeToUtf8Bytes(next));
                approved = true;
                await process.StandardInput.WriteLineAsync("{\"op\":\"confirm\"}".AsMemory(), token);
                await process.StandardInput.FlushAsync(token);
                var response = await ReadReplyAsync(process, "paired", token);
                if (response.Pin != peer.Pin) throw new InvalidDataException("Unexpected tablet certificate.");
                await process.WaitForExitAsync(token);
                if (process.ExitCode != 0) throw new InvalidDataException("Pairing failed.");
                File.Move(stage, ListPath, overwrite: true);
                Peers = next;
                return peer;
            }
            finally { File.Delete(stage); }
        }
        catch (Exception) when (deadline.IsCancellationRequested && !ct.IsCancellationRequested)
        { throw new PairingException("Pairing expired. Open pairing on the tablet again and compare the new code."); }
        catch (Exception e) when (approved && e is not OperationCanceledException)
        { throw new PairingException("Pairing didn’t finish. If the tablet shows this PC as paired, forget it in the tablet’s PC sync panel and pair again."); }
        finally { Kill(process); await stderr; }
    }

    internal async Task UnpairAsync(Peer peer, List<(string Host, int Port)> routes, CancellationToken ct)
    {
        foreach (var (host, port) in routes)
        {
            ct.ThrowIfCancellationRequested();
            using var deadline = CancellationTokenSource.CreateLinkedTokenSource(ct);
            deadline.CancelAfter(TimeSpan.FromSeconds(8));
            using var process = Start("unpair", host, port, peer.Pin);
            using var stop = deadline.Token.Register(() => Kill(process));
            process.StandardInput.Close();
            var output = process.StandardOutput.BaseStream.CopyToAsync(Stream.Null);
            var error = process.StandardError.BaseStream.CopyToAsync(Stream.Null);
            try { await process.WaitForExitAsync(deadline.Token); }
            catch (OperationCanceledException) when (!ct.IsCancellationRequested) { continue; }
            finally { Kill(process); await Task.WhenAll(output, error); }
            if (process.ExitCode != 0) continue;
            Forget(peer);
            return;
        }
        throw new PairingException("Couldn’t revoke pairing on the tablet. Check its connection or forget this PC in its PC sync panel.");
    }

    internal void Forget(Peer peer) => Save(Peers.Where(p => p.Id != peer.Id).ToArray());

    internal Peer SetManualHost(Peer peer, string? host)
    {
        host = string.IsNullOrWhiteSpace(host) ? null : host.Trim();
        if (host != null) ValidateTabletHost(host);
        var updated = peer with { ManualHost = host };
        Save(Peers.Select(p => p.Id == peer.Id ? updated : p).ToArray());
        return updated;
    }
}
