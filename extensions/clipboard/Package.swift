// swift-tools-version: 5.9
import PackageDescription

let package = Package(
    name: "RMClipboard",
    platforms: [.macOS(.v13)],
    targets: [
        .executableTarget(name: "RMClipboard", path: "mac/Sources"),
        .testTarget(name: "RMClipboardTests", dependencies: ["RMClipboard"], path: "mac/Tests")
    ]
)
