using System.Security.AccessControl;
using System.Security.Principal;

namespace Rmcsv.Clipboard;

internal static class UserStorage
{
    internal static readonly string Root = Path.Combine(
        Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), "rmcsv", "clipboard");

    internal static void SecureDirectory(string path)
    {
        using var identity = WindowsIdentity.GetCurrent();
        var owner = identity.User ?? throw new IOException("Windows account unavailable.");
        var acl = new DirectorySecurity();
        acl.SetOwner(owner);
        acl.SetAccessRuleProtection(isProtected: true, preserveInheritance: false);
        acl.AddAccessRule(new FileSystemAccessRule(owner, FileSystemRights.FullControl,
            InheritanceFlags.ContainerInherit | InheritanceFlags.ObjectInherit, PropagationFlags.None, AccessControlType.Allow));
        Apply(Root);
        Apply(path);

        void Apply(string name)
        {
            var directory = new DirectoryInfo(name);
            directory.Create(acl);
            if (directory.Attributes.HasFlag(FileAttributes.ReparsePoint))
                throw new IOException("Unexpected link in the clipboard data directory.");
            if (!owner.Equals(directory.GetAccessControl(AccessControlSections.Owner).GetOwner(typeof(SecurityIdentifier))))
                throw new UnauthorizedAccessException("Clipboard data belongs to another Windows account.");
            directory.SetAccessControl(acl);
        }
    }

    internal static void SecureFile(FileInfo file)
    {
        if (file.Attributes.HasFlag(FileAttributes.ReparsePoint))
            throw new IOException("Unexpected link in the clipboard helper cache.");
        using var identity = WindowsIdentity.GetCurrent();
        var owner = identity.User ?? throw new IOException("Windows account unavailable.");
        if (!owner.Equals(file.GetAccessControl(AccessControlSections.Owner).GetOwner(typeof(SecurityIdentifier))))
            throw new UnauthorizedAccessException("Clipboard helper belongs to another Windows account.");
        var acl = new FileSecurity();
        acl.SetAccessRuleProtection(isProtected: true, preserveInheritance: false);
        acl.AddAccessRule(new FileSystemAccessRule(owner, FileSystemRights.FullControl, AccessControlType.Allow));
        file.SetAccessControl(acl);
    }
}
