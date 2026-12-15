import AppKit
import UniformTypeIdentifiers

public typealias SaveSelection = @convention(c) (UInt, UnsafePointer<CChar>?) -> Void

// AppKit owns extension handling and overwrite confirmation. Forward the
// exact filesystem representation it approved, including repeated suffixes.
@_cdecl("rmcsv_save_panel")
public func chooseSaveDestination(
    _ name: UnsafePointer<CChar>, _ ticket: UInt, _ finish: @escaping SaveSelection
) {
    let suggested = String(cString: name)
    DispatchQueue.main.async {
        let panel = NSSavePanel()
        panel.canCreateDirectories = true
        panel.isExtensionHidden = false
        let suffix = (suggested as NSString).pathExtension
        if !suffix.isEmpty, let type = UTType(filenameExtension: suffix), !type.isDynamic {
            panel.allowedContentTypes = [type]
            panel.allowsOtherFileTypes = true
        }
        panel.nameFieldStringValue = suggested
        panel.begin { result in
            guard result == .OK, let url = panel.url, url.isFileURL else {
                finish(ticket, nil)
                return
            }
            url.withUnsafeFileSystemRepresentation { finish(ticket, $0) }
        }
    }
}
