// swift-tools-version: 5.9
import PackageDescription

let package = Package(
    name: "RMCSVClipboard",
    platforms: [.macOS(.v14)],
    targets: [
        .target(name: "RMCSVClipboard", path: "Clipboard"),
        .testTarget(name: "RMCSVClipboardTests", dependencies: ["RMCSVClipboard"], path: "Tests")
    ]
)
