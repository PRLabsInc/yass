import AppKit
import SwiftUI

struct AboutView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Column {
            VStack(spacing: 7) {
                Mark(size: 76)
                Text("yass " + versionLine).font(.system(size: 16, weight: .medium)).padding(.top, 4)
                Text("Give every AI agent its own sandbox, on your own server.").font(.system(size: 13)).foregroundStyle(Theme.text2)
                HStack(spacing: 4) {
                    Text("A product of").font(.system(size: 13)).foregroundStyle(Theme.text2)
                    link("prlabs, Inc.", "https://prlabs.si")
                }
            }
            .frame(maxWidth: .infinity)
            .padding(.top, 6)

            Block(title: "Updates") {
                if let o = model.update?.outcome, !o.ok {
                    Card {
                        Row(title: "The last update was not put in place", note: o.why, last: true) {
                            Button("OK") { Task { await model.dismissOutcome() } }.buttonStyle(GhostPill())
                        }
                    }
                }
                Card {
                    Row(title: head, note: note, extra: checked, last: true) {
                        if model.update?.kind == "ready" {
                            Button(model.restarting ? "Restarting" : "Restart to update") { Task { await model.restartToUpdate() } }
                                .buttonStyle(PrimaryPill()).disabled(model.restarting)
                        } else {
                            Button(model.busy.contains("update") ? "Checking" : "Check now") { Task { await model.checkUpdates() } }
                                .buttonStyle(GhostPill()).disabled(model.busy.contains("update") || model.update?.kind == "off")
                        }
                    }
                }
                if let e = model.formError { Text(e).font(.system(size: 12)).foregroundStyle(Theme.bad) }
            }

            Block(title: "What leaves this Mac") {
                Card {
                    Row(title: "No account, no analytics, no crash reports", last: true) { EmptyView() }
                }
            }

            Block(title: "About this version") {
                Card {
                    FactRow(name: "Name") { value("yass") }
                    FactRow(name: "Version") { value("yass \(versionLine), a product of prlabs, Inc.") }
                    FactRow(name: "Build") { value(model.about.map { $0.build == 0 ? "Development" : "\($0.build)" } ?? "") }
                    if let b = model.about?.built, !b.isEmpty { FactRow(name: "Built") { value(b) } }
                    FactRow(name: "Commit") { Text(model.about?.commit ?? "").font(Theme.mono(12)).textSelection(.enabled) }
                    FactRow(name: "This Mac") { value(model.about.map { "macOS \($0.macos), \($0.chip)" } ?? "") }
                    FactRow(name: "Made by", last: true) { link("prlabs, Inc.", "https://prlabs.si") }
                }
            }
            Text("© 2026 prlabs, Inc. Apache License 2.0.").font(.system(size: 12)).foregroundStyle(Theme.text3).padding(.top, 22)
        }
    }

    private var versionLine: String {
        guard let a = model.about else { return "" }
        return a.build == 0 ? a.version : "\(a.version) (build \(a.build))"
    }

    private var head: String {
        guard let u = model.update else { return "Checking for updates" }
        switch u.kind {
        case "ready": return u.release.map { "yass \($0.version) (build \($0.build)) is ready" } ?? "A new version is ready"
        case "off": return "Updates are off for this copy"
        case "broken": return "The last update couldn't be used"
        default:
            if let e = u.error, !e.isEmpty { return "yass couldn't get a new version" }
            return "You have the latest version"
        }
    }

    private var note: String {
        guard let u = model.update else { return "" }
        switch u.kind {
        case "ready":
            let notes = u.release?.notes ?? ""
            return notes
        case "off", "broken": return u.why ?? ""
        default: return ""
        }
    }

    private var checked: String {
        guard let u = model.update else { return "" }
        if let e = u.error, !e.isEmpty { return e }
        if let c = u.checked { return "Checked " + moment(c) + "." }
        return ""
    }

    private func value(_ s: String) -> some View {
        Text(s).font(.system(size: 13)).foregroundStyle(Theme.text).textSelection(.enabled)
    }

    private func link(_ text: String, _ url: String) -> some View {
        Button { if let u = URL(string: url) { NSWorkspace.shared.open(u) } } label: {
            Text(text).font(.system(size: 13)).foregroundStyle(Theme.accent)
        }
        .buttonStyle(.plain)
    }
}
