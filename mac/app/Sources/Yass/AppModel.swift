import AppKit
import Foundation
import Observation

enum Section: String, CaseIterable, Identifiable {
    case sandboxes = "Sandboxes"
    case runs = "Runs"
    case server = "Server"
    case settings = "Settings"
    case about = "About"
    var id: String { rawValue }
    static let tabs: [Section] = [.sandboxes, .runs, .server]
}

enum ServerTab: String, CaseIterable, Identifiable {
    case overview = "Overview"
    case accounts = "Accounts"
    case secrets = "Secrets"
    case webhooks = "Webhooks"
    case activity = "Activity"
    case log = "Log"
    var id: String { rawValue }
}

enum DetailTab: String, CaseIterable, Identifiable {
    case overview = "Overview"
    case logs = "Logs"
    case playback = "Playback"
    case desktop = "Desktop"
    var id: String { rawValue }
}

@MainActor
@Observable
final class AppModel {
    var servers: [ServerInfo] = []
    var server: String?
    var connected = false
    var connectionError: String?
    var startError: String?

    var sandboxes: [Sandbox] = []
    var stats: [String: SandboxStats] = [:]
    var history: [String: [Sample]] = [:]
    var host: HostInfo?
    var health: Health?
    var doctor: Doctor?
    var snapshots: [Snapshot] = []
    var runs: [Run] = []
    var events: [YassEvent] = []

    var section: Section = .sandboxes
    var selected: String?
    var tab: DetailTab = .overview
    var inspect: Inspect?
    var logs: [String: String] = [:]
    var playback: Playback?
    var playbackError: String?
    var playbackStep: Int?
    var playbackProposal: String?
    var forking = false
    var forkMade: PlaybackForkResult?
    var forkError: String?
    var playbackFile: String?
    var playbackAsOf = false
    var playbackCheckpoint: String?
    var blameNote: String?
    var blame: Blame?
    var blameSpans: [[CodeSpan]] = []
    var stepDiff: PlaybackDiff?
    var forwards: [String: Int] = [:]
    var listError: String?
    var desktopPort: Int?
    var notice: String?
    var busy: Set<String> = []

    var settings = AppSettings(look: "", autoUpdate: true, installCli: true)
    var cli: CLIStatus?
    var update: UpdateStatus?
    var about: AboutInfo?
    var serverTab: ServerTab = .overview
    var accounts: [AIAccount] = []
    var secrets: [SecretInfo] = []
    var webhooks: [Webhook] = []
    var daemonLog: DaemonLog?
    var daemonLogError: String?
    var serverVersion: ServerVersion?
    var progress: [String] = []
    var formError: String?
    var restarting = false
    var quitHandled = false
    private var reloadTask: Task<Void, Never>?

    private var bridge: Bridge?
    private var streamTask: Task<Void, Never>?
    private var ticks = 0
    var onFirstConnect: (() -> Void)?

    func start() {
        do {
            bridge = try Bridge.launch()
        } catch {
            startError = error.localizedDescription
            return
        }
        Task {
            await loadSettings()
            await loadAbout()
            await loadUpdate()
            await loadCLI()
            Task {
                try? await Task.sleep(for: .seconds(4))
                await loadCLI(fresh: true)
            }
            do {
                let list: ServerList = try await bridge!.send("GET", "/bridge/servers")
                servers = list.servers
                if let first = list.servers.first(where: { $0.active }) ?? list.servers.first {
                    select(server: first.name)
                }
            } catch {
                startError = error.localizedDescription
            }
        }
    }

    func applyLook() {
        switch settings.look {
        case "light": NSApp.appearance = NSAppearance(named: .aqua)
        case "dark": NSApp.appearance = NSAppearance(named: .darkAqua)
        default: NSApp.appearance = nil
        }
    }

    func loadSettings() async {
        guard let bridge else { return }
        if let s: AppSettings = try? await bridge.send("GET", "/bridge/settings") {
            settings = s
            applyLook()
        }
    }

    private func saveSettings() async {
        guard let bridge else { return }
        if let s: AppSettings = try? await bridge.send("PUT", "/bridge/settings", body: ["look": settings.look, "auto_update": settings.autoUpdate]) {
            settings = s
        }
        applyLook()
    }

    func setLook(_ look: String) {
        settings.look = look
        applyLook()
        Task { await saveSettings() }
    }

    func loadCLI(fresh: Bool = false) async {
        guard let bridge else { return }
        if let c: CLIStatus = try? await bridge.send("GET", fresh ? "/bridge/cli?fresh=1" : "/bridge/cli") { cli = c }
    }

    func setCLI(_ on: Bool) async {
        guard let bridge else { return }
        settings.installCli = on
        busy.insert("cli")
        if let c: CLIStatus = try? await bridge.send(on ? "POST" : "DELETE", "/bridge/cli") { cli = c }
        busy.remove("cli")
    }

    func setAutoUpdate(_ on: Bool) {
        settings.autoUpdate = on
        Task {
            await saveSettings()
            await loadUpdate()
        }
    }

    func loadAbout() async {
        guard let bridge else { return }
        about = try? await bridge.send("GET", "/bridge/about")
    }

    func loadUpdate() async {
        guard let bridge else { return }
        if let u: UpdateStatus = try? await bridge.send("GET", "/bridge/update") { update = u }
    }

    func checkUpdates() async {
        guard let bridge, !busy.contains("update") else { return }
        busy.insert("update")
        if let u: UpdateStatus = try? await bridge.send("POST", "/bridge/update/check") { update = u }
        busy.remove("update")
    }

    func dismissOutcome() async {
        guard let bridge else { return }
        if let u: UpdateStatus = try? await bridge.send("POST", "/bridge/update/seen") { update = u }
    }

    func restartToUpdate() async {
        guard let bridge, !restarting else { return }
        restarting = true
        do {
            let h: HandOver = try await bridge.send("POST", "/bridge/update/apply", body: ["pid": Int(ProcessInfo.processInfo.processIdentifier), "reopen": true])
            if h.handedOver {
                quitHandled = true
                NSApp.terminate(nil)
                return
            }
            formError = "The new version is not ready yet."
        } catch {
            formError = error.localizedDescription
        }
        restarting = false
    }

    func applyOnQuit() async {
        guard let bridge, !restarting, !quitHandled else { return }
        let _: HandOver? = try? await bridge.send("POST", "/bridge/update/apply", body: ["pid": Int(ProcessInfo.processInfo.processIdentifier), "reopen": false])
    }

    func refreshServers(select name: String? = nil) async {
        guard let bridge else { return }
        guard let list: ServerList = try? await bridge.send("GET", "/bridge/servers") else { return }
        servers = list.servers
        if let name, list.servers.contains(where: { $0.name == name }) {
            select(server: name)
        } else if let current = server, !list.servers.contains(where: { $0.name == current }) {
            if let next = list.servers.first(where: { $0.active }) ?? list.servers.first {
                select(server: next.name)
            } else {
                streamTask?.cancel()
                server = nil
                connected = false
                sandboxes = []
                runs = []
                host = nil
                health = nil
            }
        }
    }

    private func watchProgress() -> Task<Void, Never> {
        Task {
            while !Task.isCancelled {
                if let bridge, let p: ProgressInfo = try? await bridge.send("GET", "/bridge/progress") { progress = p.lines }
                try? await Task.sleep(for: .milliseconds(700))
            }
        }
    }

    func addServer(target: String, name: String, port: Int, identity: String) async -> Bool {
        guard let bridge, !busy.contains("server") else { return false }
        busy.insert("server")
        formError = nil
        progress = []
        let watch = watchProgress()
        defer {
            watch.cancel()
            busy.remove("server")
        }
        do {
            let added: ServerInfo = try await bridge.send("POST", "/bridge/servers", body: ["target": target, "name": name, "port": port, "identity": identity])
            await refreshServers(select: added.name)
            return true
        } catch {
            formError = error.localizedDescription
            return false
        }
    }

    func makeDefault(_ name: String) async {
        guard let bridge else { return }
        do {
            let _: Empty = try await bridge.send("POST", "/bridge/servers/\(name)/use")
            formError = nil
        } catch {
            formError = error.localizedDescription
        }
        await refreshServers()
    }

    func removeServer(_ name: String) async {
        guard let bridge else { return }
        do {
            let _: Empty = try await bridge.send("DELETE", "/bridge/servers/\(name)")
            formError = nil
        } catch {
            formError = error.localizedDescription
        }
        await refreshServers()
    }

    func loadServerVersion() async {
        guard let bridge, let server else { return }
        serverVersion = try? await bridge.send("GET", "/s/\(server)/bridge/version")
    }

    func updateServer() async {
        guard let bridge, let server, !busy.contains("server") else { return }
        busy.insert("server")
        progress = []
        let watch = watchProgress()
        do {
            let _: Empty = try await bridge.send("POST", "/s/\(server)/bridge/update-server")
            notice = nil
        } catch {
            notice = error.localizedDescription
        }
        watch.cancel()
        busy.remove("server")
        await loadServerVersion()
        await reload()
    }

    func show(_ t: ServerTab) {
        serverTab = t
        Task { await loadServerTab() }
    }

    func loadServerTab() async {
        guard let bridge, server != nil else { return }
        switch serverTab {
        case .overview:
            await loadServerVersion()
        case .accounts:
            if let l: AIAccountList = try? await bridge.send("GET", path("accounts")) { accounts = l.accounts ?? [] }
        case .secrets:
            if let l: SecretList = try? await bridge.send("GET", path("secrets")) { secrets = l.secrets ?? [] }
        case .webhooks:
            if let l: WebhookList = try? await bridge.send("GET", path("webhooks")) { webhooks = l.webhooks ?? [] }
        case .activity:
            await loadRecentEvents()
        case .log:
            do {
                daemonLog = try await bridge.send("GET", path("daemon/logs?tail=300"))
                daemonLogError = nil
            } catch {
                daemonLogError = error.localizedDescription
            }
        }
    }

    func loadRecentEvents() async {
        guard let bridge, let server else { return }
        guard let l: EventList = try? await bridge.send("GET", "/s/\(server)/bridge/events") else { return }
        var seen = Set(events.map(\.id))
        var merged = events
        for e in l.events where !seen.contains(e.id) {
            seen.insert(e.id)
            merged.append(e)
        }
        events = Array(merged.sorted { $0.timestamp > $1.timestamp }.prefix(200))
    }

    private func change(_ key: String, _ work: @escaping (Bridge) async throws -> Void) async -> Bool {
        guard let bridge else { return false }
        busy.insert(key)
        defer { busy.remove(key) }
        do {
            try await work(bridge)
            formError = nil
            await loadServerTab()
            return true
        } catch {
            formError = error.localizedDescription
            return false
        }
    }

    func addAccount(provider: String, label: String, secret: String) async -> Bool {
        await change("form") { b in let _: Empty = try await b.send("POST", self.path("accounts"), body: ["provider": provider, "label": label, "secret": secret]) }
    }

    func removeAccount(_ id: String) async {
        _ = await change(id) { b in let _: Empty = try await b.send("DELETE", self.path("accounts/\(id)")) }
    }

    func addSecret(name: String, value: String, hosts: [String]) async -> Bool {
        await change("form") { b in let _: Empty = try await b.send("POST", self.path("secrets"), body: ["name": name, "value": value, "allowed_hosts": hosts]) }
    }

    func removeSecret(_ id: String) async {
        _ = await change(id) { b in let _: Empty = try await b.send("DELETE", self.path("secrets/\(id)")) }
    }

    func addWebhook(url: String, secret: String, events: String) async -> Bool {
        await change("form") { b in let _: Empty = try await b.send("POST", self.path("webhooks"), body: ["url": url, "secret": secret, "events": events]) }
    }

    func removeWebhook(_ id: String) async {
        _ = await change(id) { b in let _: Empty = try await b.send("DELETE", self.path("webhooks/\(id)")) }
    }

    func go(_ s: Section) {
        if s == .sandboxes { closeDetail() }
        section = s
        formError = nil
        if s == .about { Task { await loadUpdate() } }
        if s == .server { Task { await loadServerTab() } }
    }

    func shutdown() { bridge?.stop() }

    func select(server name: String) {
        streamTask?.cancel()
        server = name
        connected = false
        connectionError = nil
        sandboxes = []
        stats = [:]
        history = [:]
        runs = []
        events = []
        health = nil
        doctor = nil
        snapshots = []
        accounts = []
        secrets = []
        webhooks = []
        daemonLog = nil
        serverVersion = nil
        forwards = [:]
        listError = nil
        closeDetail()
        streamTask = Task { await listen(name) }
    }

    private func listen(_ name: String) async {
        guard let bridge else { return }
        while !Task.isCancelled {
            do {
                for try await (event, data) in bridge.stream(server: name) {
                    handle(event, data)
                }
            } catch {
                if Task.isCancelled { return }
            }
            connected = false
            try? await Task.sleep(for: .seconds(2))
        }
    }

    private func handle(_ event: String, _ data: String) {
        guard let bridge else { return }
        switch event {
        case "state":
            guard let s = bridge.decode(StreamState.self, data) else { return }
            connected = s.connected
            connectionError = s.error
            if s.connected {
                Task {
                    await reload()
                    await loadServerVersion()
                    onFirstConnect?()
                    onFirstConnect = nil
                }
            }
        case "stats":
            guard let s = bridge.decode(StatsResponse.self, data) else { return }
            host = s.host
            let now = Date()
            var next: [String: SandboxStats] = [:]
            for st in s.sandboxes ?? [] {
                next[st.sandboxId] = st
                var h = history[st.sandboxId] ?? []
                h.append(Sample(time: now, cpu: st.cpuPercent, memory: st.memoryUsageMb))
                if h.count > 150 { h.removeFirst(h.count - 150) }
                history[st.sandboxId] = h
            }
            stats = next
            ticks += 1
            if selected != nil {
                if tab == .logs { Task { await loadLogs() } }
                if tab == .overview, ticks % 3 == 0 { Task { await loadInspect() } }
                if tab == .playback, ticks % 3 == 0 { Task { await loadPlayback() } }
            }
        case "runs":
            if let r = bridge.decode([Run].self, data) { runs = r }
        case "yass":
            guard let e = bridge.decode(YassEvent.self, data) else { return }
            if !events.contains(where: { $0.id == e.id }) { events.insert(e, at: 0) }
            if events.count > 200 { events.removeLast(events.count - 200) }
            reloadTask?.cancel()
            reloadTask = Task {
                try? await Task.sleep(for: .milliseconds(250))
                if Task.isCancelled { return }
                await reload()
            }
        default:
            break
        }
    }

    private func path(_ rest: String) -> String { "/s/\(server ?? "")/v1/\(rest)" }

    func reload() async {
        guard let bridge, server != nil else { return }
        do {
            let l: SandboxList = try await bridge.send("GET", path("sandboxes"))
            sandboxes = l.sandboxes.sorted { $0.createdAt > $1.createdAt }
            listError = nil
            if let sel = selected, !sandboxes.contains(where: { $0.id == sel }) { closeDetail() }
        } catch {
            listError = error.localizedDescription
        }
        health = try? await bridge.send("GET", path("health"))
        if let s: SnapshotList = try? await bridge.send("GET", path("snapshots")) { snapshots = s.snapshots }
        if selected != nil { await loadInspect() }
        if doctor == nil { await loadDoctor() }
    }

    func loadDoctor() async {
        guard let bridge else { return }
        doctor = try? await bridge.send("GET", path("doctor"))
    }

    func open(_ sandbox: Sandbox) {
        selected = sandbox.id
        tab = .overview
        inspect = nil
        logs = [:]
        clearPlayback()
        Task { await loadInspect() }
    }

    func closeDetail() {
        releaseDesktop()
        selected = nil
        inspect = nil
        logs = [:]
        tab = .overview
        clearPlayback()
    }

    private func clearPlayback() {
        playback = nil
        playbackError = nil
        playbackStep = nil
        playbackFile = nil
        playbackAsOf = false
        playbackCheckpoint = nil
        blameNote = nil
        blame = nil
        stepDiff = nil
        forkMade = nil
        forkError = nil
        playbackProposal = nil
    }

    func fork(atStep step: Int) async {
        guard let bridge, let id = selected, !forking else { return }
        forking = true
        forkMade = nil
        forkError = nil
        do {
            let made: PlaybackForkResult = try await bridge.send("POST", path("sandboxes/\(id)/playback/fork"), body: ["step": step])
            if selected == id { forkMade = made }
        } catch let e as BridgeError where e.status == 404 || e.status == 405 {
            forkError = "This server cannot fork from a step yet. Update it, then try again."
        } catch {
            forkError = error.localizedDescription
        }
        forking = false
        await reload()
        if selected == id { await loadPlayback() }
    }

    func loadPlayback() async {
        guard let bridge, let id = selected else { return }
        do {
            let p: Playback = try await bridge.send("GET", path("sandboxes/\(id)/playback"))
            guard selected == id else { return }
            let first = playback == nil
            playback = p
            playbackError = nil
            if first, let f = p.files?.first { pick(file: f.path) }
        } catch let e as BridgeError where e.status == 404 {
            playbackError = "This server does not record playback yet. Update it and the timeline starts with the next command."
        } catch {
            playbackError = error.localizedDescription
        }
    }

    func pick(file: String?) {
        playbackFile = file
        blame = nil
        Task { await loadBlame() }
    }

    func pick(proposal: String) {
        pick(step: nil)
        playbackProposal = proposal
    }

    func pick(step: Int?, checkpoint: String? = nil) {
        playbackProposal = nil
        forkMade = nil
        forkError = nil
        playbackStep = step
        playbackCheckpoint = checkpoint
        stepDiff = nil
        Task {
            await loadStepDiff()
            if playbackAsOf { await loadBlame() }
        }
    }

    func setAsOf(_ on: Bool) {
        playbackAsOf = on
        Task { await loadBlame() }
    }

    private func checkpoint(atOrBefore seq: Int) -> String? {
        var last: String?
        for s in playback?.steps ?? [] where s.seq <= seq {
            for c in s.checkpoints ?? [] { last = c.id }
        }
        return last ?? playback?.baseline
    }

    func loadBlame() async {
        guard let bridge, let id = selected, let file = playbackFile else { return }
        var q = "sandboxes/\(id)/playback/blame?path=" + (file.addingPercentEncoding(withAllowedCharacters: .alphanumerics) ?? file)
        var rewound = false
        if playbackAsOf, let seq = playbackStep, let c = playbackCheckpoint ?? checkpoint(atOrBefore: seq) {
            q += "&checkpoint=" + c
            rewound = true
        }
        do {
            let b: Blame = try await bridge.send("GET", path(q))
            if playbackFile == file {
                blame = b
                blameSpans = []
                blameNote = nil
                if let h: Highlight = try? await bridge.send("POST", "/bridge/highlight", body: ["path": file, "lines": b.lines.map(\.text)]),
                   playbackFile == file, blame?.lines.count == h.lines.count {
                    blameSpans = h.lines
                }
            }
        } catch let e as BridgeError {
            guard playbackFile == file else { return }
            blame = Blame(path: file, lines: [])
            if e.status == 404 {
                blameNote = rewound ? "This file did not exist at this point." : "This file no longer exists. Pick a step and rewind to see it."
            } else {
                blameNote = e.message
            }
        } catch {
            if playbackFile == file {
                blame = Blame(path: file, lines: [])
                blameNote = error.localizedDescription
            }
        }
    }

    func loadStepDiff() async {
        guard let bridge, let id = selected, let seq = playbackStep,
              let step = playback?.steps?.first(where: { $0.seq == seq }),
              let c = playbackCheckpoint ?? step.checkpoints?.last(where: { $0.kind != "outside" })?.id else { return }
        if let d: PlaybackDiff = try? await bridge.send("GET", path("sandboxes/\(id)/playback/diff?checkpoint=\(c)")), playbackStep == seq { stepDiff = d }
    }

    func show(_ t: DetailTab) {
        if tab == .desktop, t != .desktop { releaseDesktop() }
        tab = t
        Task {
            switch t {
            case .overview: await loadInspect()
            case .logs: await loadLogs()
            case .playback: await loadPlayback()
            case .desktop: await openDesktop()
            }
        }
    }

    func loadInspect() async {
        guard let bridge, let id = selected else { return }
        if let i: Inspect = try? await bridge.send("GET", path("sandboxes/\(id)/inspect")), selected == id { inspect = i }
    }

    func loadLogs() async {
        guard let bridge, let id = selected else { return }
        if let l: LogsResponse = try? await bridge.send("GET", path("sandboxes/\(id)/logs?tail=200")), selected == id { logs = l.logs }
    }

    private func openDesktop() async {
        guard let id = selected, desktopPort == nil else { return }
        desktopPort = await forward(sandbox: id, port: 6080, track: false)
    }

    private func releaseDesktop() {
        guard let port = desktopPort, let bridge else { return }
        desktopPort = nil
        Task { let _: Empty? = try? await bridge.send("DELETE", "/bridge/forward/\(port)") }
    }

    @discardableResult
    func forward(sandbox id: String, port: Int, track: Bool = true) async -> Int? {
        guard let bridge else { return nil }
        do {
            let f: ForwardResponse = try await bridge.send("POST", "/s/\(server ?? "")/bridge/forward", body: ["sandbox": id, "port": port])
            if track { forwards["\(id):\(port)"] = f.localPort }
            return f.localPort
        } catch {
            notice = error.localizedDescription
            return nil
        }
    }

    private func act(_ key: String, _ work: @escaping (Bridge) async throws -> Void) async {
        guard let bridge else { return }
        busy.insert(key)
        do {
            try await work(bridge)
            notice = nil
        } catch {
            notice = error.localizedDescription
        }
        busy.remove(key)
        await reload()
    }

    func create(name: String, browser: Bool, noInternet: Bool) async {
        await act("new") { b in
            var body: [String: Any] = ["name": name, "browser": browser]
            if noInternet { body["network_policy"] = "deny" }
            let _: Sandbox = try await b.send("POST", self.path("sandboxes"), body: body)
        }
    }

    func stop(_ id: String) async {
        await act(id) { b in let _: Sandbox = try await b.send("POST", self.path("sandboxes/\(id)/stop")) }
    }

    func resume(_ id: String) async {
        await act(id) { b in let _: Sandbox = try await b.send("POST", self.path("sandboxes/\(id)/resume")) }
    }

    func fork(_ id: String, name: String) async {
        await act(id) { b in let _: Sandbox = try await b.send("POST", self.path("sandboxes/\(id)/fork"), body: ["name": name]) }
    }

    func delete(_ id: String) async {
        if selected == id { closeDetail() }
        await act(id) { b in let _: Empty = try await b.send("DELETE", self.path("sandboxes/\(id)")) }
    }

    func deleteSnapshot(_ id: String) async {
        await act(id) { b in let _: Empty = try await b.send("DELETE", self.path("snapshots/\(id)")) }
    }

    func run(prompt: String, agent: String, browser: Bool) async {
        await act("run") { b in
            let _: Run = try await b.send("POST", "/s/\(self.server ?? "")/bridge/run", body: ["prompt": prompt, "agent": agent, "browser": browser])
        }
    }

    func sandbox(named name: String) -> Sandbox? { sandboxes.first { $0.name == name || $0.id == name } }
}
