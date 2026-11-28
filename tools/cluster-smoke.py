#!/usr/bin/env python3
"""Exercise HTTP GET BYOS delivery on the current cluster in an isolated namespace.

Requires kubectl and a controller image available to the cluster. Reuses
identical installed CRDs and removes only resources created by this run.
"""

import argparse
import base64
import datetime
import json
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import uuid
from contextlib import contextmanager
from pathlib import Path

import helm_install
import overlay_checks

ROOT = Path(__file__).resolve().parents[1]
CRDS = helm_install.CRDS
kubectl = helm_install.kubectl


def wait(check, timeout=60):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if check():
            return
        time.sleep(0.5)
    raise RuntimeError("cluster check did not converge")


@contextmanager
def forwarded(namespace, port, directory, target="deployment/arprt-arprt"):
    with (directory / ("forward-" + str(port))).open("w+") as log:
        process = subprocess.Popen(
            ["kubectl", "-n", namespace, "port-forward", target, ":" + str(port)],
            stdout=log,
            stderr=log,
        )
        try:

            def ready():
                log.seek(0)
                return "Forwarding from 127.0.0.1:" in log.read()

            wait(ready, 15)
            log.seek(0)
            local = next(
                line.split(" ->")[0].rsplit(":", 1)[1]
                for line in log.read().splitlines()
                if line.startswith("Forwarding from 127.0.0.1:")
            )
            yield "http://127.0.0.1:" + local
        finally:
            process.terminate()
            process.wait(timeout=10)


def request(base, path, headers):
    """Return protocol status/headers/body without logging device credentials."""
    req = urllib.request.Request(base + path, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=15) as response:
            return response.status, response.headers, response.read()
    except urllib.error.HTTPError as response:
        return response.code, response.headers, response.read()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    helm_install.arguments(parser)
    args = parser.parse_args()
    namespace = "arprt-http-" + uuid.uuid4().hex[:8]
    with tempfile.TemporaryDirectory(prefix="arprt-smoke-") as temporary:
        directory = Path(temporary)
        installation = helm_install.Installation(args, namespace, directory)
        try:
            installation.install()

            kubectl(
                "-n",
                namespace,
                "create",
                "configmap",
                "renderer",
                "--from-file=renderer.py="
                + str(ROOT / "examples/renderers/http/gray-bands/renderer.py"),
            )

            def apply(obj):
                kubectl(
                    "-n",
                    namespace,
                    "apply",
                    "--validate=strict",
                    "-f",
                    "-",
                    input=json.dumps(obj),
                )

            apply(
                {
                    "apiVersion": "apps/v1",
                    "kind": "Deployment",
                    "metadata": {"name": "renderer"},
                    "spec": {
                        "replicas": 1,
                        "selector": {"matchLabels": {"app": "renderer"}},
                        "template": {
                            "metadata": {"labels": {"app": "renderer"}},
                            "spec": {
                                "automountServiceAccountToken": False,
                                "containers": [
                                    {
                                        "name": "renderer",
                                        "image": "python:3.13-alpine",
                                        "command": ["python3", "/app/renderer.py"],
                                        "ports": [{"containerPort": 8000}],
                                        "volumeMounts": [
                                            {
                                                "name": "script",
                                                "mountPath": "/app",
                                                "readOnly": True,
                                            }
                                        ],
                                    }
                                ],
                                "volumes": [
                                    {
                                        "name": "script",
                                        "configMap": {"name": "renderer"},
                                    }
                                ],
                            },
                        },
                    },
                }
            )
            apply(
                {
                    "apiVersion": "v1",
                    "kind": "Service",
                    "metadata": {"name": "renderer"},
                    "spec": {
                        "selector": {"app": "renderer"},
                        "ports": [{"port": 8000, "targetPort": 8000}],
                    },
                }
            )
            for sample in ["screens.yaml", "device.yaml"]:
                kubectl(
                    "-n",
                    namespace,
                    "apply",
                    "--validate=strict",
                    "-f",
                    str(ROOT / "examples/custom-resources" / sample),
                )
            kubectl(
                "-n",
                namespace,
                "patch",
                "arprtscreen",
                "photo",
                "--type=merge",
                "-p",
                json.dumps(
                    {
                        "spec": {
                            "source": {
                                "http": {
                                    "url": "http://renderer:8000/?encoding=indexed"
                                }
                            },
                            "refreshInterval": "5m",
                            "overlay": None,
                        }
                    }
                ),
            )
            # Secret reads are restricted to the supplied auth and MAC sources.
            account = "system:serviceaccount:" + namespace + ":arprt-arprt"
            for ns, verb, resource, allowed in [
                (namespace, "list", CRDS[0], True),
                (namespace, "get", "secret/living-room-auth", True),
                (namespace, "get", "secret/living-room-identity", True),
                (namespace, "get", "secret/unrelated", False),
                (namespace, "list", "secrets", False),
                (namespace, "patch", "secret/living-room-auth", True),
                (namespace, "patch", "secret/living-room-identity", False),
                (namespace, "patch", "secret/unrelated", False),
                (namespace, "delete", "secret/living-room-auth", False),
                (namespace, "create", "secrets", False),
                (namespace, "update", "secret/living-room-identity", False),
                ("default", "patch", "secret/living-room-auth", False),
                ("default", "list", CRDS[0], False),
                (namespace, "create", "jobs", True),
            ]:
                answer = kubectl(
                    "auth",
                    "can-i",
                    verb,
                    resource,
                    "--as=" + account,
                    "-n",
                    ns,
                    check=False,
                )
                if (answer.stdout.strip() == "yes") != allowed:
                    raise RuntimeError("runtime RBAC did not match scoped permissions")
            for deployment in ["renderer", "arprt-arprt"]:
                kubectl(
                    "-n",
                    namespace,
                    "rollout",
                    "status",
                    "deployment/" + deployment,
                    "--timeout=180s",
                )
            prefix = "/arprt/devices/" + namespace + "/living-room"
            headers = {
                "ID": "02:00:00:00:00:01",
                "Model": "og",
                "FW-Version": "1.8.17",
                "Width": "800",
                "Height": "480",
                "Battery-Voltage": "3.91",
                "RSSI": "-48",
            }

            def fetch(base, path, authenticated=True, request_headers=None):
                return request(
                    base, path, (request_headers or headers) if authenticated else {}
                )

            def display(base, path):
                status, _, body = fetch(base, path + "/api/display")
                value = json.loads(body)
                if status != 200 or value["status"] != 0:
                    raise RuntimeError("display did not deliver an image")
                if (
                    not value["image_url"].startswith(
                        "https://byos.example.test" + prefix + "/images/"
                    )
                    or len(value["filename"]) > 31
                ):
                    raise RuntimeError("public image URL or firmware filename broken")
                return value

            with forwarded(namespace, 8081, directory) as base:
                for endpoint in ["healthz", "readyz"]:
                    if fetch(base, "/" + endpoint, False)[0] != 200:
                        raise RuntimeError("probe failed")
            with forwarded(namespace, 8080, directory) as base:
                if fetch(base, prefix + "/api/display")[0] != 401:
                    raise RuntimeError("display provisioned a key before setup")
                status, _, body = fetch(base, prefix + "/api/setup")
                token = json.loads(body).get("api_key", "")
                if status != 200 or len(base64.urlsafe_b64decode(token + "=")) != 32:
                    raise RuntimeError("pairing failed")
                headers["Access-Token"] = token
                stored_auth = json.loads(
                    kubectl(
                        "-n",
                        namespace,
                        "get",
                        "secret",
                        "living-room-auth",
                        "-o",
                        "json",
                    ).stdout
                )
                if base64.b64decode(stored_auth["data"]["apiKey"]).decode() != token:
                    raise RuntimeError("setup returned an unpersisted key")
                # Reapply keyless metadata exactly as declared by the chart.
                apply(
                    {
                        "apiVersion": "v1",
                        "kind": "Secret",
                        "metadata": {"name": "living-room-auth"},
                        "type": "Opaque",
                    }
                )
                if (
                    json.loads(fetch(base, prefix + "/api/setup")[2]).get("api_key")
                    != token
                ):
                    raise RuntimeError("GitOps re-apply reset the generated key")
                device = json.loads(
                    kubectl(
                        "-n",
                        namespace,
                        "get",
                        "arprtdevice",
                        "living-room",
                        "-o",
                        "json",
                    ).stdout
                )
                if (
                    device["status"]["hardwareID"] != headers["ID"]
                    or "hardwareID" in device["spec"]
                ):
                    raise RuntimeError(
                        "automatic MAC registration rewrote spec or failed to record status"
                    )
                # Exercise all sources on live Kubernetes without changing source
                # selection after resource creation. All MACs are synthetic.
                for peer, identity in [
                    ("inline-peer", {"hardwareID": "02:00:00:00:00:04"}),
                    (
                        "secret-peer",
                        {
                            "hardwareIDSecretRef": {
                                "name": "living-room-identity",
                                "key": "mac",
                            }
                        },
                    ),
                    ("pending-peer", {}),
                ]:
                    apply(
                        {
                            "apiVersion": device["apiVersion"],
                            "kind": device["kind"],
                            "metadata": {"name": peer},
                            "spec": {**device["spec"], **identity},
                        }
                    )
                identity_secret = {
                    "apiVersion": "v1",
                    "kind": "Secret",
                    "metadata": {"name": "living-room-identity"},
                    "stringData": {"mac": "02:00:00:00:00:02"},
                }
                apply(identity_secret)
                peer_prefix = prefix.rsplit("/", 1)[0]
                for peer, mac in [
                    ("inline-peer", "02:00:00:00:00:04"),
                    ("secret-peer", "02:00:00:00:00:02"),
                ]:
                    peer_headers = {**headers, "ID": mac}
                    status, _, body = fetch(
                        base,
                        peer_prefix + "/" + peer + "/api/setup",
                        request_headers=peer_headers,
                    )
                    if status != 200 or json.loads(body)["api_key"] != token:
                        raise RuntimeError("configured MAC setup failed")
                if fetch(base, peer_prefix + "/pending-peer/api/setup")[0] != 503:
                    raise RuntimeError("duplicate automatic registration succeeded")
                pending = json.loads(
                    kubectl(
                        "-n",
                        namespace,
                        "get",
                        "arprtdevice",
                        "pending-peer",
                        "-o",
                        "json",
                    ).stdout
                )
                if pending.get("status", {}).get("hardwareID"):
                    raise RuntimeError("failed setup registered a duplicate MAC")
                identity_secret["stringData"]["mac"] = "02:00:00:00:00:03"
                apply(identity_secret)
                for mac in ["02:00:00:00:00:02", "02:00:00:00:00:03"]:
                    if (
                        fetch(
                            base,
                            peer_prefix + "/secret-peer/api/display",
                            request_headers={**headers, "ID": mac},
                        )[0]
                        != 403
                    ):
                        raise RuntimeError("Secret change replaced the registered MAC")
                identity_secret["stringData"]["mac"] = "02:00:00:00:00:02"
                apply(identity_secret)
                kubectl(
                    "-n",
                    namespace,
                    "patch",
                    "arprtdevice",
                    "living-room",
                    "--subresource=status",
                    "--type=merge",
                    "-p",
                    json.dumps({"status": {"hardwareID": None}}),
                )
                if (
                    fetch(
                        base,
                        prefix + "/api/setup",
                        request_headers={**headers, "ID": "02:00:00:00:00:05"},
                    )[0]
                    != 403
                ):
                    raise RuntimeError(
                        "status loss allowed replacement of the PVC binding"
                    )
                if fetch(base, prefix + "/api/setup")[0] != 200:
                    raise RuntimeError("setup did not recover the status mirror")
                status, image_headers, logo = fetch(
                    base, prefix + "/setup-logo.png", False
                )
                if status != 200 or len(logo) != int(image_headers["Content-Length"]):
                    raise RuntimeError("anonymous setup image failed")
                kubectl(
                    "-n",
                    namespace,
                    "patch",
                    "arprtdevice",
                    "living-room",
                    "--type=merge",
                    "-p",
                    json.dumps(
                        {
                            "spec": {
                                "display": {
                                    "safeAreaInsets": {
                                        "top": 4,
                                        "bottom": 4,
                                        "left": 12,
                                        "right": 12,
                                    }
                                }
                            }
                        }
                    ),
                )
                render_start = datetime.datetime.now(datetime.timezone.utc)
                first = display(base, prefix)
                render_end = datetime.datetime.now(datetime.timezone.utc)
                image_path = first["image_url"].removeprefix(
                    "https://byos.example.test"
                )
                status, image_headers, image = fetch(base, image_path)
                if (
                    status != 200
                    or len(image) != int(image_headers["Content-Length"])
                    or image_headers["Content-Type"] != "image/png"
                ):
                    raise RuntimeError("authenticated image fetching failed")
                if fetch(base, image_path, False)[0] != 403:
                    raise RuntimeError("anonymous display image accepted")
                if display(base, prefix) != first:
                    raise RuntimeError("fresh artifact was not reused")
                for rotation in (90, 180, 270):
                    kubectl(
                        "-n",
                        namespace,
                        "patch",
                        "arprtdevice",
                        "living-room",
                        "--type=merge",
                        "-p",
                        json.dumps({"spec": {"rotation": rotation}}),
                    )
                    rotated = display(base, prefix)
                    rotated_path = rotated["image_url"].removeprefix(
                        "https://byos.example.test"
                    )
                    if rotated["status"] != 0 or fetch(base, rotated_path)[2] == image:
                        raise RuntimeError(
                            "GET renderer did not apply desired rotation"
                        )
                    if display(base, prefix) != rotated:
                        raise RuntimeError("rotated GET output was not reused")
                    if fetch(base, image_path)[2] != image:
                        raise RuntimeError("rotation change revoked an issued image")
                kubectl(
                    "-n",
                    namespace,
                    "patch",
                    "arprtdevice",
                    "living-room",
                    "--type=merge",
                    "-p",
                    json.dumps({"spec": {"rotation": 0}}),
                )
                if display(base, prefix) != first:
                    raise RuntimeError(
                        "default rotation lost original compatible output"
                    )
            state = json.loads(
                kubectl(
                    "-n", namespace, "get", "arprtdevice", "living-room", "-o", "json"
                ).stdout
            )["status"]
            if (
                state["battery"]["voltage"] != 3.91
                or state["network"]["rssi"] != -48
                or token in json.dumps(state)
            ):
                raise RuntimeError("telemetry or credential exclusion failed")
            # Restart with prefix stripping and a renderer outage. PVC issuance and
            # stale success must survive; generated URLs retain the external prefix.
            kubectl("-n", namespace, "scale", "deployment/renderer", "--replicas=0")
            wait(
                lambda: (
                    not json.loads(
                        kubectl(
                            "-n",
                            namespace,
                            "get",
                            "pods",
                            "-l",
                            "app=renderer",
                            "-o",
                            "json",
                        ).stdout
                    )["items"]
                )
            )
            kubectl(
                "-n",
                namespace,
                "patch",
                "arprtscreen",
                "photo",
                "--type=merge",
                "-p",
                json.dumps({"spec": {"refreshInterval": "1s"}}),
            )
            installation.settings["byos"]["proxyStripsPrefix"] = True
            installation.settings["display"] = {"overlayTimeZone": "Asia/Tokyo"}
            installation.upgrade()
            kubectl(
                "-n",
                namespace,
                "rollout",
                "status",
                "deployment/arprt-arprt",
                "--timeout=180s",
            )
            stripped = prefix.removeprefix("/arprt")
            with forwarded(namespace, 8080, directory) as base:
                if fetch(base, image_path.removeprefix("/arprt"))[2] != image:
                    raise RuntimeError("image or issuance lost on restart")
                if display(base, stripped) != first:
                    raise RuntimeError(
                        "outage failed to preserve the last compatible image"
                    )
                status, _, body = fetch(base, stripped + "/api/setup")
                if status != 200 or json.loads(body).get("api_key") != token:
                    raise RuntimeError("setup availability or key lost after restart")
                if (
                    fetch(
                        base,
                        stripped + "/api/display",
                        request_headers={**headers, "ID": "02:00:00:00:00:05"},
                    )[0]
                    != 403
                ):
                    raise RuntimeError("PVC restart lost the registered MAC")
                # Draw from stale renderer bytes, using embedded zoneinfo in scratch.
                kubectl(
                    "-n",
                    namespace,
                    "patch",
                    "arprtscreen",
                    "photo",
                    "--type=merge",
                    "-p",
                    json.dumps(
                        {
                            "spec": {
                                "overlay": {
                                    "enabled": True,
                                }
                            }
                        }
                    ),
                )
                composite = display(base, stripped)
                composite_path = composite["image_url"].removeprefix(
                    "https://byos.example.test/arprt"
                )
                composite_bytes = fetch(base, composite_path)[2]
                overlay_checks.assert_overlay(
                    image,
                    composite_bytes,
                    safe_top=4,
                    safe_bottom=4,
                    safe_left=12,
                    safe_right=12,
                )
                shown = datetime.datetime.strptime(
                    overlay_checks.timestamp(
                        composite_bytes,
                        safe_top=4,
                        safe_bottom=4,
                        safe_left=12,
                        safe_right=12,
                    ),
                    "%Y-%m-%d %H:%M",
                )
                shown = shown.replace(
                    tzinfo=datetime.timezone(datetime.timedelta(hours=9))
                ).astimezone(datetime.timezone.utc)
                if (
                    not render_start.replace(second=0, microsecond=0)
                    <= shown
                    <= render_end.replace(second=0, microsecond=0)
                ):
                    raise RuntimeError(
                        "overlay lost original timestamp or scratch IANA timezone"
                    )
                headers["Percent-Charged"] = "20.5"
                fractional = display(base, stripped)
                if fractional["filename"] == composite["filename"]:
                    raise RuntimeError(
                        "current fractional percentage did not change battery icon"
                    )
                status = json.loads(
                    kubectl(
                        "-n",
                        namespace,
                        "get",
                        "arprtdevice",
                        "living-room",
                        "-o",
                        "json",
                    ).stdout
                )["status"]
                if status["battery"]["percent"] != 20.5:
                    raise RuntimeError("fractional percentage lost in status")
                # USB presence alone never establishes active charging.
                headers["USB-Connected"] = "true"
                if display(base, stripped)["filename"] != fractional["filename"]:
                    raise RuntimeError("USB inferred active charging")
                headers["Battery-Charging"] = "invalid"
                if display(base, stripped)["filename"] != fractional["filename"]:
                    raise RuntimeError("invalid charging fell back to USB")
                headers["Battery-Charging"] = "1"
                charging = display(base, stripped)
                charging_bytes = fetch(
                    base,
                    charging["image_url"].removeprefix(
                        "https://byos.example.test/arprt"
                    ),
                )[2]
                overlay_checks.assert_overlay(
                    image,
                    charging_bytes,
                    safe_top=4,
                    safe_bottom=4,
                    safe_left=12,
                    safe_right=12,
                )
                if charging["filename"] == fractional["filename"]:
                    raise RuntimeError("known charging mark did not replace the level")
                headers["USB-Connected"] = "false"
                if display(base, stripped)["filename"] != charging["filename"]:
                    raise RuntimeError("USB changed known charging mark identity")
                headers["USB-Connected"] = "true"
                headers["Battery-Charging"] = "0"
                if display(base, stripped)["filename"] != fractional["filename"]:
                    raise RuntimeError("USB overrode explicit not-charging state")
                headers.pop("USB-Connected")
                headers.pop("Battery-Charging")
                # Enter sleep with a normal overlay already recorded on the PVC.
                start = (
                    datetime.datetime.now(datetime.timezone.utc)
                    + datetime.timedelta(seconds=105)
                ).replace(second=0, microsecond=0)
                end = start + datetime.timedelta(minutes=4)
                kubectl(
                    "-n",
                    namespace,
                    "patch",
                    "arprtdevice",
                    "living-room",
                    "--type=merge",
                    "-p",
                    json.dumps(
                        {
                            "spec": {
                                "sleep": {
                                    "start": start.strftime("%H:%M"),
                                    "end": end.strftime("%H:%M"),
                                    "timeZone": "UTC",
                                }
                            }
                        }
                    ),
                )
                normal = display(base, stripped)
                kubectl(
                    "-n",
                    namespace,
                    "patch",
                    "arprtscreen",
                    "photo",
                    "--type=merge",
                    "-p",
                    json.dumps({"spec": {"overlay": {"showSleepState": True}}}),
                )
                time.sleep(
                    max(
                        0,
                        (
                            start - datetime.datetime.now(datetime.timezone.utc)
                        ).total_seconds(),
                    )
                )
                sleep = display(base, stripped)
                if (
                    sleep["filename"] == normal["filename"]
                    or not 0 < sleep["refresh_rate"] <= 240
                ):
                    raise RuntimeError("Sleep did not issue an overlay")
                sleep_path = sleep["image_url"].removeprefix(
                    "https://byos.example.test/arprt"
                )
                status, _, sleep_bytes = fetch(base, sleep_path)
                if status != 200:
                    raise RuntimeError("Sleep image authorization failed")
                overlay_checks.assert_overlay(
                    image,
                    sleep_bytes,
                    width=388,
                    safe_top=4,
                    safe_bottom=4,
                    safe_left=12,
                    safe_right=12,
                )
            kubectl("-n", namespace, "rollout", "restart", "deployment/arprt-arprt")
            kubectl(
                "-n",
                namespace,
                "rollout",
                "status",
                "deployment/arprt-arprt",
                "--timeout=180s",
            )
            with forwarded(namespace, 8080, directory) as base:
                status, _, persisted = fetch(base, sleep_path)
                if status != 200 or persisted != sleep_bytes:
                    raise RuntimeError("Sleep image or issuance was lost on restart")
                replay = display(base, stripped)
                if (replay.get("filename"), replay.get("image_url")) != (
                    sleep["filename"],
                    sleep["image_url"],
                ) or not 0 < replay["refresh_rate"] <= sleep["refresh_rate"]:
                    raise RuntimeError("Sleep replay changed image or wake time")
                kubectl(
                    "-n",
                    namespace,
                    "patch",
                    "arprtdevice",
                    "living-room",
                    "--type=merge",
                    "-p",
                    json.dumps({"spec": {"sleep": None}}),
                )
                if display(base, stripped)["filename"] != normal["filename"]:
                    raise RuntimeError(
                        "removing sleep did not restore the normal overlay"
                    )
                kubectl(
                    "-n",
                    namespace,
                    "patch",
                    "arprtscreen",
                    "photo",
                    "--type=merge",
                    "-p",
                    json.dumps({"spec": {"overlay": {"scale": 100}}}),
                )
                if (
                    display(base, stripped) != first
                    or fetch(base, composite_path)[2] != composite_bytes
                ):
                    raise RuntimeError(
                        "layout fallback or issued composite retention failed"
                    )
                # Changing UID while the renderer is down must yield initial pending.
                screen = json.loads(
                    kubectl(
                        "-n", namespace, "get", "arprtscreen", "photo", "-o", "json"
                    ).stdout
                )
                kubectl("-n", namespace, "delete", "arprtscreen", "photo")
                apply(
                    {
                        "apiVersion": screen["apiVersion"],
                        "kind": screen["kind"],
                        "metadata": {"name": "photo"},
                        "spec": screen["spec"],
                    }
                )
                status, _, body = fetch(base, stripped + "/api/display")
                if status != 200 or json.loads(body) != {"status": 202}:
                    raise RuntimeError(
                        "replacement resource borrowed an obsolete image"
                    )
            print(
                "PASS: generated/stable key, default setup, GitOps re-apply, three MAC sources, duplicates, Secret changes, status recovery, both prefix modes, display, PNG fetch, auth, telemetry, rotation, reuse, scratch timezone, overlays/fractional telemetry/fallback, Sleep overlay and PVC restart, outage, initial pending and scoped RBAC"
            )
        finally:
            installation.cleanup()
            print("Disposable Helm test resources removed; existing CRDs untouched")


if __name__ == "__main__":
    main()
