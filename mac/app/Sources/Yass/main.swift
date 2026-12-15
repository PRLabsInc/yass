import AppKit
import SwiftUI
import WebKit

final class FreeWindow: NSWindow {
    var free = false
    override func constrainFrameRect(_ frameRect: NSRect, to screen: NSScreen?) -> NSRect {
        free ? frameRect : super.constrainFrameRect(frameRect, to: screen)
    }
}

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    let model = AppModel()
    var window: FreeWindow!

    func applicationDidFinishLaunching(_ note: Notification) {
        let env = ProcessInfo.processInfo.environment
        let peek = env["YASS_PEEK"] == "1"
        var size = NSSize(width: 1180, height: 760)
        if let parts = env["YASS_PEEK_SIZE"]?.split(separator: "x").compactMap({ Double($0) }), parts.count == 2 {
            size = NSSize(width: parts[0], height: parts[1])
        }
        window = FreeWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView], backing: .buffered, defer: false)
        window.title = "yass"
        window.titlebarAppearsTransparent = true
        window.titleVisibility = .hidden
        window.isReleasedWhenClosed = false
        window.minSize = NSSize(width: 860, height: 560)
        window.contentView = NSHostingView(rootView: RootView().environment(model))
        if let a = env["YASS_PEEK_APPEARANCE"] { window.appearance = NSAppearance(named: a == "dark" ? .darkAqua : .aqua) }
        buildMenu()
        if peek {
            Peek.prepare(model, env: env, window: window)
            window.free = true
            var origin = NSPoint(x: (NSScreen.screens.map { $0.frame.maxX }.max() ?? 0) + 200, y: 0)
            if let parts = env["YASS_PEEK_ORIGIN"]?.split(separator: ",").compactMap({ Double($0) }), parts.count == 2 {
                origin = NSPoint(x: parts[0], y: parts[1])
            }
            window.setFrameOrigin(origin)
            window.orderFrontRegardless()
            print("window \(window.windowNumber)")
            fflush(stdout)
        } else {
            window.center()
            window.setFrameAutosaveName("main")
            window.makeKeyAndOrderFront(nil)
            NSApp.activate(ignoringOtherApps: true)
        }
        model.start()
    }

    private var leaving = false

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        if leaving || model.quitHandled { return .terminateNow }
        leaving = true
        Task {
            await model.applyOnQuit()
            NSApp.reply(toApplicationShouldTerminate: true)
        }
        return .terminateLater
    }

    func applicationWillTerminate(_ note: Notification) { model.shutdown() }

    @objc func showAbout(_ sender: Any?) { model.go(.about) }
    @objc func showSettings(_ sender: Any?) { model.go(.settings) }
    @objc func checkForUpdates(_ sender: Any?) {
        model.go(.about)
        Task { await model.checkUpdates() }
    }
    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { true }

    private func buildMenu() {
        let main = NSMenu()
        let app = NSMenuItem()
        app.submenu = NSMenu()
        app.submenu?.addItem(withTitle: "About yass", action: #selector(showAbout(_:)), keyEquivalent: "")
        app.submenu?.addItem(withTitle: "Check for Updates…", action: #selector(checkForUpdates(_:)), keyEquivalent: "")
        app.submenu?.addItem(.separator())
        app.submenu?.addItem(withTitle: "Settings…", action: #selector(showSettings(_:)), keyEquivalent: ",")
        app.submenu?.addItem(.separator())
        app.submenu?.addItem(withTitle: "Hide yass", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        app.submenu?.addItem(.separator())
        app.submenu?.addItem(withTitle: "Quit yass", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        main.addItem(app)
        let edit = NSMenuItem()
        edit.submenu = NSMenu(title: "Edit")
        edit.submenu?.addItem(withTitle: "Cut", action: #selector(NSText.cut(_:)), keyEquivalent: "x")
        edit.submenu?.addItem(withTitle: "Copy", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        edit.submenu?.addItem(withTitle: "Paste", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        edit.submenu?.addItem(withTitle: "Select All", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        main.addItem(edit)
        let win = NSMenuItem()
        win.submenu = NSMenu(title: "Window")
        win.submenu?.addItem(withTitle: "Minimize", action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        win.submenu?.addItem(withTitle: "Close", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        main.addItem(win)
        NSApp.mainMenu = main
    }
}

@MainActor
enum Peek {
    static func prepare(_ model: AppModel, env: [String: String], window: NSWindow) {
        let screens = (env["YASS_PEEK_SCREEN"] ?? "sandboxes").split(separator: ";").map(String.init)
        let actions = (env["YASS_PEEK_ACTIONS"] ?? "").split(separator: ";").map(String.init)
        let out = env["YASS_PEEK_OUT"]
        let settle = Double(env["YASS_PEEK_SETTLE"] ?? "") ?? 3
        let go: () -> Void = {
            Task {
                for a in actions { await perform(model, a) }
                await model.reload()
                for (i, screen) in screens.enumerated() {
                    if screen.hasPrefix("sheet:") {
                        if let out { sheetShot(model, String(screen.dropFirst(6)), appearance: window.effectiveAppearance, to: "\(out)/\(i)-sheet-\(screen.dropFirst(6))") }
                        continue
                    }
                    show(model, screen)
                    guard let out else { continue }
                    try? await Task.sleep(for: .seconds(i == 0 ? settle + 5 : settle))
                    let name = "\(out)/\(i)-\(screen.replacingOccurrences(of: ":", with: "-").replacingOccurrences(of: "/", with: "_"))"
                    await snapshot(window, to: name)
                }
                if out != nil {
                    print("done")
                    fflush(stdout)
                    if env["YASS_PEEK_STAY"] == "1" { return }
                    await model.applyOnQuit()
                    model.quitHandled = true
                    NSApp.terminate(nil)
                }
            }
        }
        model.onFirstConnect = go
        Task {
            try? await Task.sleep(for: .seconds(Double(env["YASS_PEEK_ALONE"] ?? "") ?? 6))
            if model.onFirstConnect != nil, !model.connected {
                model.onFirstConnect = nil
                go()
            }
        }
    }

    private static func sheetShot(_ model: AppModel, _ kind: String, appearance: NSAppearance, to name: String) {
        let root: AnyView
        switch kind {
        case "addserver": root = AnyView(AddServerSheet())
        case "account": root = AnyView(AddAccountSheet())
        case "secret": root = AnyView(AddSecretSheet())
        case "webhook": root = AnyView(AddWebhookSheet())
        case "newsandbox": root = AnyView(NewSandboxSheet())
        default: return
        }
        let host = NSHostingView(rootView: root.environment(model).background(Theme.bg))
        let size = host.fittingSize
        let holder = NSWindow(contentRect: NSRect(x: -20000, y: -20000, width: size.width, height: size.height), styleMask: [.borderless], backing: .buffered, defer: false)
        holder.appearance = appearance
        holder.contentView = host
        host.layoutSubtreeIfNeeded()
        guard let rep = host.bitmapImageRepForCachingDisplay(in: host.bounds) else { return }
        host.cacheDisplay(in: host.bounds, to: rep)
        try? rep.representation(using: .png, properties: [:])?.write(to: URL(fileURLWithPath: name + ".png"))
    }

    private static func snapshot(_ window: NSWindow, to name: String) async {
        guard let view = window.contentView, let rep = view.bitmapImageRepForCachingDisplay(in: view.bounds) else { return }
        view.cacheDisplay(in: view.bounds, to: rep)
        try? rep.representation(using: .png, properties: [:])?.write(to: URL(fileURLWithPath: name + ".png"))
        if let web = find(WKWebView.self, in: view), let image = try? await web.takeSnapshot(configuration: nil),
           let tiff = image.tiffRepresentation, let webRep = NSBitmapImageRep(data: tiff) {
            try? webRep.representation(using: .png, properties: [:])?.write(to: URL(fileURLWithPath: name + "-web.png"))
        }
    }

    private static func find<T: NSView>(_ type: T.Type, in view: NSView) -> T? {
        if let v = view as? T { return v }
        for sub in view.subviews { if let v = find(type, in: sub) { return v } }
        return nil
    }

    private static func perform(_ model: AppModel, _ action: String) async {
        let p = action.split(separator: ":", maxSplits: 2).map(String.init)
        guard let verb = p.first else { return }
        let arg = p.count > 1 ? p[1] : ""
        switch verb {
        case "new": await model.create(name: arg, browser: p.count > 2 && p[2] == "browser", noInternet: false)
        case "stop": if let s = model.sandbox(named: arg) { await model.stop(s.id) }
        case "resume": if let s = model.sandbox(named: arg) { await model.resume(s.id) }
        case "fork": if let s = model.sandbox(named: arg), p.count > 2 { await model.fork(s.id, name: p[2]) }
        case "delete": if let s = model.sandbox(named: arg) { await model.delete(s.id) }
        case "run": if p.count > 2 { await model.run(prompt: p[2], agent: arg, browser: false) }
        case "forward": if let s = model.sandbox(named: arg), p.count > 2, let port = Int(p[2]) { await model.forward(sandbox: s.id, port: port) }
        case "wait": try? await Task.sleep(for: .seconds(Double(arg) ?? 1))
        case "check": await model.checkUpdates()
        case "restart": await model.restartToUpdate()
        case "look": model.setLook(arg == "system" ? "" : arg)
        case "auto": model.setAutoUpdate(arg == "on")
        case "cli": await model.setCLI(arg == "on")
        case "use": await model.makeDefault(arg)
        case "forget": await model.removeServer(arg)
        case "secret":
            let q = (p.count > 2 ? p[2] : "").split(separator: "|").map(String.init)
            if q.count == 2 { model.serverTab = .secrets; _ = await model.addSecret(name: arg, value: q[0], hosts: [q[1]]) }
        case "unsecret":
            model.serverTab = .secrets
            await model.loadServerTab()
            if let s = model.secrets.first(where: { $0.name == arg }) { await model.removeSecret(s.id) }
        case "webhook":
            model.serverTab = .webhooks
            _ = await model.addWebhook(url: (p.count > 2 ? arg + ":" + p[2] : arg), secret: "", events: "")
        case "unwebhook":
            model.serverTab = .webhooks
            await model.loadServerTab()
            for w in model.webhooks { await model.removeWebhook(w.id) }
        case "addserver":
            let q = (p.count > 2 ? p[2] : "").split(separator: "|", omittingEmptySubsequences: false).map(String.init)
            if q.count == 3 { _ = await model.addServer(target: arg, name: q[0], port: Int(q[1]) ?? 22, identity: q[2]) }
        case "updateserver": await model.updateServer()
        default: break
        }
        if let n = model.notice { print("notice \(action): \(n)"); fflush(stdout) }
        if let n = model.formError { print("form \(action): \(n)"); fflush(stdout) }
    }

    private static func show(_ model: AppModel, _ screen: String) {
        let p = screen.split(separator: ":").map(String.init)
        switch p.first {
        case "runs": model.section = .runs
        case "settings": model.go(.settings)
        case "about": model.go(.about)
        case "server":
            model.section = .server
            model.show(p.count > 1 ? (ServerTab.allCases.first { $0.rawValue.lowercased() == p[1] } ?? .overview) : .overview)
        case "sandbox":
            model.section = .sandboxes
            if p.count > 1, let s = model.sandbox(named: p[1]) {
                model.open(s)
                if p.count > 2, let t = DetailTab.allCases.first(where: { $0.rawValue.lowercased() == p[2] }) { model.show(t) }
                if p.count > 3 {
                    Task {
                        try? await Task.sleep(for: .seconds(2))
                        model.pick(file: p[3] == "-" ? nil : p[3])
                        if p.count > 4, let n = Int(p[4]) {
                            let states = (model.playback?.steps?.first(where: { $0.seq == n })?.checkpoints ?? []).filter { $0.kind != "outside" }
                            model.pick(step: n, checkpoint: p.count > 5 && p[5] == "first" ? states.first?.id : nil)
                        }
                        if p.count > 6, p[6] == "rewind" { model.setAsOf(true) }
                    }
                }
            }
        default:
            model.closeDetail()
            model.section = .sandboxes
        }
    }
}

MainActor.assumeIsolated {
    let app = NSApplication.shared
    let delegate = AppDelegate()
    app.delegate = delegate
    app.setActivationPolicy(ProcessInfo.processInfo.environment["YASS_PEEK"] == "1" ? .accessory : .regular)
    app.run()
}
