import Foundation

struct ServerInfo: Decodable, Identifiable, Hashable {
    let name: String
    let host: String
    let user: String
    let port: Int
    let provider: String?
    let active: Bool
    var id: String { name }
}

struct ServerList: Decodable { let servers: [ServerInfo] }

struct Sandbox: Decodable, Identifiable, Hashable {
    let id: String
    let name: String
    let runtime: String
    let image: String
    let status: String
    let vcpus: Int
    let memoryMb: Int
    let networkPolicy: String?
    let browser: Bool?
    let createdAt: String
    var isRunning: Bool { status == "running" }
}

struct SandboxList: Decodable { let sandboxes: [Sandbox] }

struct SandboxStats: Decodable, Hashable {
    let sandboxId: String
    let name: String
    let status: String
    let cpuPercent: Double
    let memoryUsageMb: Double
    let memoryLimitMb: Double
    let pids: Int
    let netRxBytes: UInt64
    let netTxBytes: UInt64
}

struct HostInfo: Decodable, Hashable {
    let hostname: String
    let os: String
    let arch: String
    let cpus: Int
    let memoryTotalMb: Int
    let memoryAvailableMb: Int
    let diskFreeGb: Int
    let provider: String?
    let providerName: String?
}

struct StatsResponse: Decodable {
    let host: HostInfo
    let sandboxes: [SandboxStats]?
}

struct Health: Decodable {
    let status: String
    let version: String
    let uptimeSeconds: Int
    let host: HostInfo
    let runtime: String?
    let activeSandboxes: Int
    let totalSandboxes: Int
}

struct DoctorCheck: Decodable, Identifiable, Hashable {
    let name: String
    let status: String
    let detail: String
    let hint: String?
    var id: String { name }
}

struct Doctor: Decodable {
    let ok: Bool
    let serverVersion: String
    let runtime: String
    let checks: [DoctorCheck]
}

struct Snapshot: Decodable, Identifiable, Hashable {
    let id: String
    let name: String
    let storageRef: String
    let createdAt: String
}

struct SnapshotList: Decodable { let snapshots: [Snapshot] }

struct YassEvent: Decodable, Identifiable, Hashable {
    let id: String
    let type: String
    let sandboxId: String?
    let message: String?
    let timestamp: String
}

struct SandboxProcess: Decodable, Hashable {
    let pid: Int
    let user: String
    let cpu: String
    let mem: String
    let command: String
}

struct Inspect: Decodable {
    let sandbox: Sandbox
    let running: Bool
    let ip: String?
    let network: String?
    let runtimeDetail: String?
    let listeningPorts: [Int]?
    let processes: [SandboxProcess]?
    let recentEvents: [YassEvent]?
}

struct LogsResponse: Decodable { let logs: [String: String] }

struct Run: Decodable, Identifiable, Hashable {
    let id: String
    let agent: String
    let prompt: String
    let sandbox: String?
    let status: String
    let exitCode: Int
    let stdout: String?
    let stderr: String?
    let error: String?
    let elapsedSec: Double
}

struct PlaybackFile: Decodable, Hashable, Identifiable {
    let path: String
    let status: String?
    let added: Int?
    let removed: Int?
    let lastStep: Int?
    var id: String { path }
}

struct PlaybackCheckpoint: Decodable, Hashable, Identifiable {
    let id: String
    let step: Int?
    let kind: String?
    let at: String?
    let files: [PlaybackFile]?
}

struct PlaybackStep: Decodable, Hashable, Identifiable {
    let seq: Int
    let startedAt: String?
    let durationMs: Int?
    let command: String
    let exitCode: Int?
    let status: String
    let stdout: String?
    let stderr: String?
    let truncated: Bool?
    let checkpoints: [PlaybackCheckpoint]?
    var id: Int { seq }
    var files: [PlaybackFile] {
        var seen: [String: PlaybackFile] = [:]
        for c in checkpoints ?? [] where c.kind != "outside" { for f in c.files ?? [] { seen[f.path] = f } }
        return seen.values.sorted { $0.path < $1.path }
    }
    var outsideFiles: [PlaybackFile] {
        (checkpoints ?? []).filter { $0.kind == "outside" }.flatMap { $0.files ?? [] }
    }
}

struct PlaybackProposal: Decodable, Hashable, Identifiable {
    let id: String
    let at: String?
    let afterStep: Int
    let tool: String?
    let command: String
    let source: String?
    let status: String
    let reason: String?
}

struct PlaybackSummary: Decodable, Hashable {
    let steps: Int
    let failedSteps: Int?
    let filesChanged: Int?
    let notRecorded: [String]?
}

struct Playback: Decodable {
    let recording: Bool?
    let fileStates: Bool?
    let fileStatesReason: String?
    let baseline: String?
    let summary: PlaybackSummary
    let files: [PlaybackFile]?
    let steps: [PlaybackStep]?
    let notRun: [PlaybackProposal]?
    let forks: [PlaybackFork]?
    let forkedFrom: PlaybackFork?
}

struct PlaybackFork: Decodable, Hashable {
    let sandboxId: String
    let name: String
    let checkpoint: String
    let step: Int
    let at: String?
}

struct PlaybackForkResult: Decodable {
    let sandbox: Sandbox
    let source: String
    let checkpoint: String
    let step: Int
}

struct BlameLine: Decodable, Hashable, Identifiable {
    let line: Int
    let text: String
    let checkpoint: String?
    let step: Int?
    let kind: String?
    var id: Int { line }
}

struct Blame: Decodable {
    let path: String
    let lines: [BlameLine]
}

struct CodeSpan: Decodable, Hashable {
    let k: String?
    let t: String
}

struct Highlight: Decodable {
    let language: String
    let lines: [[CodeSpan]]
}

struct PlaybackDiff: Decodable {
    let diff: String
    let truncated: Bool?
}

struct ForwardResponse: Decodable { let localPort: Int }
struct StreamState: Decodable { let connected: Bool; let error: String? }
struct Empty: Decodable {}

struct Sample: Identifiable, Hashable {
    let time: Date
    let cpu: Double
    let memory: Double
    var id: Date { time }
}

func parseTime(_ s: String) -> Date? {
    var t = s
    if let dot = t.firstIndex(of: "."), let end = t[dot...].firstIndex(where: { $0 == "Z" || $0 == "+" || $0 == "-" }) {
        t.removeSubrange(dot..<end)
    }
    return ISO8601DateFormatter().date(from: t)
}

func ago(_ s: String) -> String {
    guard let d = parseTime(s) else { return s }
    let f = RelativeDateTimeFormatter()
    f.unitsStyle = .abbreviated
    return f.localizedString(for: d, relativeTo: Date())
}

func duration(_ seconds: Int) -> String {
    if seconds < 60 { return "\(seconds)s" }
    if seconds < 3600 { return "\(seconds / 60)m" }
    if seconds < 86400 { return "\(seconds / 3600)h \(seconds % 3600 / 60)m" }
    return "\(seconds / 86400)d \(seconds % 86400 / 3600)h"
}

struct AppSettings: Decodable {
    var look: String
    var autoUpdate: Bool
    var installCli: Bool
}

struct CLIStatus: Decodable {
    let installed: Bool
    let path: String
    let version: String
    let bundled: String
    let carried: Bool
    let managed: Bool
    let outdated: Bool
    let shell: String
    let onPath: Bool
    let profile: String
    let line: String
    let dir: String
    let error: String?

    var plainVersion: String { version.hasPrefix("v") ? String(version.dropFirst()) : version }

    var summary: String {
        if !installed { return carried ? "Not installed" : "" }
        if outdated && !managed { return "\(plainVersion) in \(dir). Older than this app: run yass update" }
        if onPath { return "\(plainVersion) in \(dir), \(shell)" }
        if !line.isEmpty { return "\(shell) cannot find it. Add: \(line)" }
        return "Add \(dir) to your PATH"
    }

    var detail: String {
        installed && !profile.isEmpty ? "Added to \(profile)" : ""
    }
}

struct ReleaseInfo: Decodable, Hashable {
    let version: String
    let build: Int
    let notes: String
}

struct InstallOutcome: Decodable, Hashable {
    let build: Int
    let ok: Bool
    let why: String
}

struct UpdateStatus: Decodable {
    let kind: String
    let why: String?
    let release: ReleaseInfo?
    let version: String
    let build: Int
    let checked: String?
    let error: String?
    let busy: Bool
    let staged: Bool
    let autoUpdate: Bool
    let outcome: InstallOutcome?
}

struct AboutInfo: Decodable {
    let version: String
    let build: Int
    let commit: String
    let built: String
    let macos: String
    let chip: String
    let data: String
}

struct HandOver: Decodable { let handedOver: Bool }

struct ProgressInfo: Decodable {
    let working: String
    let lines: [String]
}

struct ServerVersion: Decodable {
    let app: String
    let server: String
    let same: Bool
    let canUpdate: Bool
    let older: Bool
}

struct AIAccount: Decodable, Identifiable, Hashable {
    let id: String
    let provider: String
    let label: String
    let enabled: Bool
    let createdAt: String
}

struct AIAccountList: Decodable { let accounts: [AIAccount]? }

struct SecretInfo: Decodable, Identifiable, Hashable {
    let id: String
    let name: String
    let placeholder: String
    let allowedHosts: [String]?
    let createdAt: String
}

struct SecretList: Decodable { let secrets: [SecretInfo]? }

struct Webhook: Decodable, Identifiable, Hashable {
    let id: String
    let url: String
    let events: String
    let createdAt: String
}

struct WebhookList: Decodable { let webhooks: [Webhook]? }

struct EventList: Decodable { let events: [YassEvent] }

struct DaemonLog: Decodable {
    let source: String
    let lines: String
}

struct AIProvider: Identifiable, Hashable {
    let id: String
    let name: String
    static let all = [
        AIProvider(id: "anthropic", name: "Anthropic"),
        AIProvider(id: "openai", name: "OpenAI"),
        AIProvider(id: "gemini", name: "Google Gemini"),
        AIProvider(id: "xai", name: "xAI"),
        AIProvider(id: "openrouter", name: "OpenRouter"),
        AIProvider(id: "deepseek", name: "DeepSeek"),
        AIProvider(id: "mistral", name: "Mistral"),
        AIProvider(id: "moonshot", name: "Moonshot AI"),
    ]
    static func name(_ id: String) -> String { all.first { $0.id == id }?.name ?? id }
}

func moment(_ s: String) -> String {
    guard let d = parseTime(s) else { return s }
    let f = DateFormatter()
    f.doesRelativeDateFormatting = true
    f.dateStyle = .medium
    f.timeStyle = .short
    let text = f.string(from: d)
    return text.prefix(1).lowercased() + text.dropFirst()
}
