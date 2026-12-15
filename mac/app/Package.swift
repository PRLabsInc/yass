// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "Yass",
    platforms: [.macOS(.v14)],
    targets: [.executableTarget(name: "Yass", path: "Sources/Yass")]
)
