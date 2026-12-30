"""Zero-dependency Python SDK for yassd (/v1 API)."""

from __future__ import annotations

import fnmatch
import io
import json
import tarfile
import posixpath
import os
import urllib.error
import urllib.parse
import urllib.request
from typing import Any


def _remote(value: str) -> tuple[str, str]:
    name, sep, path = value.partition(":")
    if not sep or not name or "/" in name or "\\" in name or not path.startswith("/"):
        return "", value
    return name, path


def _seg(value: str) -> str:
    return urllib.parse.quote(str(value), safe="")


class YassError(RuntimeError):
    def __init__(self, status: int, message: str):
        super().__init__(f"yass ({status}): {message}")
        self.status = status


class YassClient:
    def __init__(
        self,
        base_url: str | None = None,
        token: str | None = None,
        timeout: int = 300,
    ):
        self.base_url = (base_url or os.environ.get("YASS_API_BASE", "http://127.0.0.1:7742")).rstrip("/")
        self.token = token or os.environ.get("YASS_TOKEN", "")
        self.timeout = timeout

    def _request(self, method: str, path: str, body: dict[str, Any] | None = None, wait: int = 0) -> Any:
        data = json.dumps(body).encode("utf-8") if body is not None else None
        headers = {"Accept": "application/json"}
        if data is not None:
            headers["Content-Type"] = "application/json"
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"

        req = urllib.request.Request(f"{self.base_url}{path}", data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=wait or self.timeout) as resp:
                raw = resp.read().decode("utf-8")
                return json.loads(raw) if raw else {}
        except urllib.error.HTTPError as e:
            msg = e.read().decode("utf-8", errors="ignore")
            raise YassError(e.code, msg) from e

    def health(self) -> dict[str, Any]:
        return self._request("GET", "/v1/health")

    def list_sandboxes(self) -> list[dict[str, Any]]:
        return self._request("GET", "/v1/sandboxes").get("sandboxes", [])

    def create_sandbox(
        self,
        name: str = "",
        image: str = "ubuntu:24.04",
        from_snapshot: str = "",
        vcpus: int = 2,
        memory_mb: int = 2048,
        network_policy: str = "",
        browser: bool = False,
        idle_timeout_sec: int = 0,
    ) -> dict[str, Any]:
        return self._request(
            "POST",
            "/v1/sandboxes",
            {
                "name": name,
                "image": image,
                "from": from_snapshot,
                "vcpus": vcpus,
                "memory_mb": memory_mb,
                "network_policy": network_policy,
                "browser": browser,
                "idle_timeout_sec": idle_timeout_sec,
            },
        )

    def exec(self, sandbox: str, command: str, work_dir: str = "", timeout_seconds: int = 60) -> dict[str, Any]:
        return self._request(
            "POST",
            f"/v1/sandboxes/{_seg(sandbox)}/exec",
            {"command": command, "work_dir": work_dir, "timeout_seconds": timeout_seconds},
            wait=max(self.timeout, timeout_seconds + 120),
        )

    def cp(self, src: str, dst: str, exclude: list[str] | None = None) -> dict[str, Any]:
        src_box, src_path = _remote(src)
        dst_box, dst_path = _remote(dst)
        if bool(src_box) == bool(dst_box):
            raise ValueError("one side must be a sandbox path, written as <sandbox>:/absolute/path")
        if dst_box:
            return self._cp_in(src, dst_box, dst_path, exclude or [])
        return self._cp_out(src_box, src_path, dst)

    def _files(self, method: str, sandbox: str, path: str, data: bytes | None) -> bytes:
        headers = {"Content-Type": "application/gzip"} if data is not None else {}
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        url = f"{self.base_url}/v1/sandboxes/{_seg(sandbox)}/files?path={urllib.parse.quote(path, safe='')}"
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=max(self.timeout, 3600)) as resp:
                return resp.read()
        except urllib.error.HTTPError as e:
            raise YassError(e.code, e.read().decode("utf-8", errors="ignore")) from e

    def _cp_in(self, src: str, sandbox: str, path: str, exclude: list[str]) -> dict[str, Any]:
        buf = io.BytesIO()
        with tarfile.open(fileobj=buf, mode="w:gz") as tar:
            if os.path.isdir(src):
                target = posixpath.normpath(path)

                def keep(info: tarfile.TarInfo) -> tarfile.TarInfo | None:
                    rel = info.name
                    if any(fnmatch.fnmatch(rel, pat.rstrip("/")) or fnmatch.fnmatch(posixpath.basename(rel), pat.rstrip("/")) for pat in exclude):
                        return None
                    info.uid = info.gid = 0
                    info.uname = info.gname = ""
                    return info

                for name in sorted(os.listdir(src)):
                    tar.add(os.path.join(src, name), arcname=name, filter=keep)
            else:
                name = os.path.basename(src) if path.endswith("/") else posixpath.basename(path)
                target = posixpath.normpath(path) if path.endswith("/") else posixpath.dirname(posixpath.normpath(path))
                tar.add(src, arcname=name)
        return json.loads(self._files("PUT", sandbox, target, buf.getvalue()))

    def _cp_out(self, sandbox: str, path: str, dst: str) -> dict[str, Any]:
        raw = self._files("GET", sandbox, posixpath.normpath(path), None)
        with tarfile.open(fileobj=io.BytesIO(raw), mode="r:gz") as tar:
            members = tar.getmembers()
            if members and members[0].isfile() and members[0].name not in (".", "./"):
                target = os.path.join(dst, os.path.basename(members[0].name)) if dst.endswith(os.sep) or os.path.isdir(dst) else dst
                os.makedirs(os.path.dirname(os.path.abspath(target)), exist_ok=True)
                with open(target, "wb") as out:
                    out.write(tar.extractfile(members[0]).read())
                return {"path": target, "files": 1}
            os.makedirs(dst, exist_ok=True)
            tar.extractall(dst, filter="data")
            return {"path": dst, "files": sum(1 for m in members if m.isfile())}

    def fork(self, source: str, name: str = "") -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(source)}/fork", {"name": name})

    def snapshot(self, sandbox: str, name: str) -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(sandbox)}/snapshots", {"name": name})

    def stop(self, sandbox: str) -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(sandbox)}/stop")

    def pause(self, sandbox: str) -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(sandbox)}/pause")

    def resume(self, sandbox: str) -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(sandbox)}/resume")

    def verify(
        self,
        sandbox: str,
        port: int = 3000,
        path: str = "/",
        require_browser: bool = False,
        include_screenshot: bool = False,
    ) -> dict[str, Any]:
        return self._request(
            "POST",
            f"/v1/sandboxes/{_seg(sandbox)}/verify",
            {
                "port": port,
                "path": path,
                "require_browser": require_browser,
                "include_screenshot": include_screenshot,
            },
        )

    def screenshot(self, sandbox: str) -> dict[str, Any]:
        return self._request("GET", f"/v1/sandboxes/{_seg(sandbox)}/computer/screenshot")

    def click(self, sandbox: str, x: int, y: int, button: str = "left") -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(sandbox)}/computer/click", {"x": x, "y": y, "button": button})

    def type(self, sandbox: str, text: str) -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(sandbox)}/computer/type", {"text": text})

    def key(self, sandbox: str, combo: str) -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(sandbox)}/computer/key", {"combo": combo})

    def scroll(self, sandbox: str, x: int, y: int, dx: int = 0, dy: int = 0) -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(sandbox)}/computer/scroll", {"x": x, "y": y, "dx": dx, "dy": dy})

    def cursor(self, sandbox: str) -> dict[str, Any]:
        return self._request("GET", f"/v1/sandboxes/{_seg(sandbox)}/computer/cursor")

    def browser(self, sandbox: str, tool: str, **arguments: Any) -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(sandbox)}/browser/tools/{_seg(tool)}", arguments)

    def pool(self) -> dict[str, Any]:
        return self._request("GET", "/v1/pool?memory=1")

    def pool_set(self, browser: int) -> dict[str, Any]:
        return self._request("PUT", "/v1/pool", {"browser": browser})

    def playback(
        self,
        sandbox: str,
        steps: bool = True,
        output: bool = True,
        from_step: int = 0,
        limit: int = 0,
    ) -> dict[str, Any]:
        query: dict[str, Any] = {}
        if not steps:
            query["steps"] = "false"
        if not output:
            query["output"] = "false"
        if from_step > 0:
            query["from"] = from_step
        if limit > 0:
            query["limit"] = limit
        suffix = f"?{urllib.parse.urlencode(query)}" if query else ""
        return self._request("GET", f"/v1/sandboxes/{_seg(sandbox)}/playback{suffix}")

    def playback_diff(self, sandbox: str, checkpoint: str) -> dict[str, Any]:
        query = urllib.parse.urlencode({"checkpoint": checkpoint})
        return self._request("GET", f"/v1/sandboxes/{_seg(sandbox)}/playback/diff?{query}")

    def playback_blame(self, sandbox: str, path: str, checkpoint: str = "") -> dict[str, Any]:
        query = {"path": path}
        if checkpoint:
            query["checkpoint"] = checkpoint
        return self._request("GET", f"/v1/sandboxes/{_seg(sandbox)}/playback/blame?{urllib.parse.urlencode(query)}")

    def playback_fork(self, sandbox: str, step: int, name: str = "") -> dict[str, Any]:
        return self._request("POST", f"/v1/sandboxes/{_seg(sandbox)}/playback/fork", {"step": step, "name": name})

    def playback_export(self, sandbox: str, content: bool = True) -> dict[str, Any]:
        suffix = "" if content else "?content=false"
        return self._request("GET", f"/v1/sandboxes/{_seg(sandbox)}/playback/export{suffix}")

    def delete(self, sandbox: str) -> dict[str, Any]:
        return self._request("DELETE", f"/v1/sandboxes/{_seg(sandbox)}")

    def add_webhook(self, url: str, secret: str = "", events: str = "*") -> dict[str, Any]:
        return self._request("POST", "/v1/webhooks", {"url": url, "secret": secret, "events": events})
