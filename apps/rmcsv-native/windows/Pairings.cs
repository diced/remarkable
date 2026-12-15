using System.ComponentModel;
using System.Diagnostics;
using System.Net;
using System.Net.NetworkInformation;
using System.Text;
using System.Text.Json;
using System.Text.Json.Serialization;

namespace Rmcsv.Clipboard;

internal sealed record Peer(string Host, string Pin, string? ManualHost = null)
{
    [JsonIgnore] public string Id => Pin;
    [JsonIgnore] public string ServiceId => Pin[..12];
}

// Only project-authored messages belong in user-visible pairing failures.
internal sealed class PairingException(string message) : IOException(message) { }

internal sealed class Pairings
{
    private static readonly string DirectoryPath = Path.Combine(UserStorage.Root, "pairing");
    private static readonly string ListPath = Path.Combine(DirectoryPath, "devices.json");
    private static readonly UTF8Encoding Utf8 = new(false);
    private static readonly JsonSerializerOptions WireJson = new() { PropertyNamingPolicy = JsonNamingPolicy.CamelCase };
    private sealed record Reply(string Op, string? Code, string? Pin);

    internal IReadOnlyList<Peer> Peers { get; private set; }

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

    internal static void ValidateTabletHost(string host)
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

    private static Process Start(string operation, string? host = null, int port = 0, string? pin = null)
    {
        var info = new ProcessStartInfo(LinkExecutable.GetPath())
        {
            UseShellExecute = false, CreateNoWindow = true, WorkingDirectory = DirectoryPath,
            RedirectStandardInput = true, RedirectStandardOutput = true, RedirectStandardError = true,
            StandardInputEncoding = Utf8, StandardOutputEncoding = Utf8
        };
        info.ArgumentList.Add(operation);
        info.ArgumentList.Add("--state");
        info.ArgumentList.Add(DirectoryPath);
        if (host != null)
        {
            info.ArgumentList.Add("--host");
            info.ArgumentList.Add(host);
            info.ArgumentList.Add("--port");
            info.ArgumentList.Add(port.ToString(System.Globalization.CultureInfo.InvariantCulture));
        }
        if (pin != null)
        {
            info.ArgumentList.Add("--pin");
            info.ArgumentList.Add(pin);
        }
        try { return Process.Start(info) ?? throw new PairingException("Couldn’t start the clipboard connection."); }
        catch (Win32Exception) { throw new PairingException("Couldn’t start the clipboard connection helper."); }
    }

    internal static bool ProtectIdentity()
    {
        UserStorage.SecureDirectory(DirectoryPath);
        UserStorage.SecureFile(new FileInfo(Path.Combine(DirectoryPath, "identity.pem")));
        using var process = Start("protect");
        try { return process.WaitForExit(8000) && process.ExitCode == 0; }
        finally { Kill(process); }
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
            using var comparison = CancellationTokenSource.CreateLinkedTokenSource(token);
            var watch = WatchComparisonAsync(process, comparison);
            bool matched;
            try { matched = confirm(code, comparison.Token); }
            finally { comparison.Cancel(); await watch; }
            token.ThrowIfCancellationRequested();
            if (process.HasExited) throw new PairingException("Pairing closed. Open Pair PC on the tablet and try again.");
            if (!matched) throw new OperationCanceledException();
            // A stale manual override must not win over the address we just paired through.
            var peer = new Peer(host, request.Pin!);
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
                // This pin-checked response is the tablet's committed pairing.
                // A late cancel during helper shutdown must not lose it.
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

    // The tablet can close pairing while the user is looking at the code.
    private static async Task WatchComparisonAsync(Process process, CancellationTokenSource comparison)
    {
        try { await process.WaitForExitAsync(comparison.Token); }
        catch (OperationCanceledException) when (comparison.IsCancellationRequested) { return; }
        comparison.Cancel();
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
