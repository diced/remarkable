using System.ComponentModel;

namespace Rmcsv.Clipboard;

internal static class PairingDialogs
{
    internal static bool ConfirmCode(string code, CancellationToken ct)
    {
        using var codeFont = new Font(SystemFonts.MessageBoxFont!.FontFamily, 22f);
        var digits = new Label
        {
            Text = $"{code[..4]}  {code[4..]}", AccessibleName = code,
            AutoSize = true, Font = codeFont, Anchor = AnchorStyles.None
        };
        using var form = CreateDialog("Verify pairing",
            "Check all eight digits on your reMarkable.\nIf they match, approve on both devices.",
            digits, new Button { Text = "Codes match" });
        return Confirm(form, ct);
    }

    internal static bool ConfirmForget(string address, CancellationToken ct)
    {
        using var form = CreateDialog("Forget this reMarkable?",
            $"Couldn’t revoke pairing on {address}.\n" +
            "Forget it here, then revoke this PC in the tablet’s PC sync panel.",
            null, new Button { Text = "Forget on this PC" });
        return Confirm(form, ct);
    }

    // Pairing can be canceled from the tray or GPUI during a modal dialog.
    private static bool Confirm(Form form, CancellationToken ct)
    {
        form.ActiveControl = (Control?)form.CancelButton;
        var ui = SynchronizationContext.Current!;
        using var registration = ct.Register(() => ui.Post(_ => { if (!form.IsDisposed) form.Close(); }, null));
        return !ct.IsCancellationRequested && form.ShowDialog() == DialogResult.OK && !ct.IsCancellationRequested;
    }

    private static Form CreateDialog(string title, string description, Control? field, Button ok)
    {
        var form = new Form
        {
            Text = title, StartPosition = FormStartPosition.CenterScreen,
            AutoScaleDimensions = new SizeF(96, 96), AutoScaleMode = AutoScaleMode.Dpi,
            AutoSize = true, AutoSizeMode = AutoSizeMode.GrowAndShrink,
            FormBorderStyle = FormBorderStyle.FixedDialog, MinimizeBox = false, MaximizeBox = false
        };
        var layout = new TableLayoutPanel
        {
            AutoSize = true, AutoSizeMode = AutoSizeMode.GrowAndShrink, Dock = DockStyle.Fill,
            Padding = new Padding(16), ColumnCount = 1, RowCount = 3
        };
        layout.ColumnStyles.Add(new ColumnStyle(SizeType.AutoSize));
        for (int row = 0; row < layout.RowCount; row++) layout.RowStyles.Add(new RowStyle(SizeType.AutoSize));
        var instructions = new Label
        {
            Text = description, UseMnemonic = false, AutoSize = true,
            MinimumSize = new Size(400, 0), MaximumSize = new Size(400, 0),
            Margin = new Padding(0, 0, 0, 12)
        };
        layout.Controls.Add(instructions, 0, 0);
        if (field != null)
        {
            field.Margin = new Padding(0, 0, 0, 16);
            layout.Controls.Add(field, 0, 1);
        }

        var buttons = new FlowLayoutPanel
        {
            AutoSize = true, AutoSizeMode = AutoSizeMode.GrowAndShrink,
            WrapContents = false, Anchor = AnchorStyles.Right, Margin = Padding.Empty
        };
        ok.AutoSize = true;
        ok.DialogResult = DialogResult.OK;
        var cancel = new Button { Text = "Cancel", AutoSize = true, DialogResult = DialogResult.Cancel };
        buttons.Controls.Add(ok);
        buttons.Controls.Add(cancel);
        layout.Controls.Add(buttons, 0, 2);
        form.Controls.Add(layout);
        form.CancelButton = cancel;
        return form;
    }

    internal static string? Prompt(string title, string description, string value, string action, bool allowBlank = false)
    {
        var input = new TextBox
        {
            Text = value, PlaceholderText = allowBlank ? "Automatic discovery" : "Tablet IP address or hostname",
            AccessibleName = "Tablet IP address or hostname",
            Anchor = AnchorStyles.Left | AnchorStyles.Right
        };
        var ok = new Button { Text = action, Enabled = allowBlank || !string.IsNullOrWhiteSpace(value) };
        using var form = CreateDialog(title, description, input, ok);
        input.TextChanged += (_, _) => ok.Enabled = allowBlank || !string.IsNullOrWhiteSpace(input.Text);
        form.FormClosing += (_, e) =>
        {
            string host = input.Text.Trim();
            if (form.DialogResult != DialogResult.OK || (allowBlank && host.Length == 0)) return;
            try { Pairings.ValidateTabletHost(host); }
            catch (Exception error) when (error is PairingException or Win32Exception or InvalidOperationException)
            {
                e.Cancel = true;
                string message = error is PairingException ? error.Message : "Windows couldn’t check the network address. Try again.";
                MessageBox.Show(form, message, title, MessageBoxButtons.OK, MessageBoxIcon.Warning);
                input.Focus();
                input.SelectAll();
            }
        };
        form.AcceptButton = ok;
        form.ActiveControl = input;
        return form.ShowDialog() == DialogResult.OK ? input.Text.Trim() : null;
    }
}
