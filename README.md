# ARPRT - An unofficial Kubernetes controller for TRMNL BYOS

Render your [TRMNL](https://trmnl.com/) screens with HTTP GET, POST or Kubernetes
Jobs, and cycle through them with ordered playlists or automatic discovery.

ARPRT is an independent, unofficial project. It is not affiliated with or
endorsed by TRMNL.

## Renderers

Build your own renderer as an HTTP endpoint or a Kubernetes Job. You can also
use renderers maintained by the ARPRT project to display weather forecasts,
calendar agendas, RSS feeds, photos, Prometheus metrics, or countdowns.

![Weather screen showing current conditions, hourly outlook, and a seven-day forecast](notes/images/weather-renderer.png)

*Example output from the ARPRT-maintained Weather renderer.*

[Build your own renderer](notes/RENDERERS.md) ·
[Browse ARPRT-maintained renderers](https://github.com/dayflower/arprt-renderers#renderers)

## Installation and pairing

Install the controller from GHCR with Helm 4. Helm 4.3.0 is verified on Kubernetes
1.36.0+ within minor 1.36; other Helm 4 versions are unverified and Helm 3 is
unsupported. The controller requires a filesystem ReadWriteOnce PVC. See the
[security and support boundary](#security-and-support-boundary) for storage,
device and deployment limits.

For image builds and local chart installation, see
[DEVELOP](notes/DEVELOP.md#local-chart-installation).

### Published chart installation

Choose a chart version from [Releases](https://github.com/dayflower/arprt/releases).
The [controller chart](charts/arprt/README.md#values) includes CRDs and pins the
matching controller image for `linux/amd64` and `linux/arm64`.

Start with a fresh cluster without ARPRT CRDs and a fresh namespace/PVC.
The installer needs cluster-level CRD permissions and permissions to create the
namespaced chart resources; the running controller uses only namespace-scoped RBAC.

1. Create `/path/to/private-values.yaml` outside the repository:

   ```yaml
   byos:
     publicBaseURL: https://byos.example.com/arprt
   credentials:
     authSecrets:
       - name: living-room-auth
         create: true
   ```

   Configure `persistence.storageClass` if the cluster has no default.
2. Install the selected chart version:

   ```sh
   helm install home oci://ghcr.io/dayflower/charts/arprt \
     --version <chart-version> --namespace arprt --create-namespace --wait \
     --values /path/to/private-values.yaml
   ```

   One operation installs the CRDs and controller. Registry login, a source
   checkout and an image build are unnecessary. For separately managed CRDs,
   follow [separate CRD management](#separate-crd-management) before installing
   the controller.

   Expose Service `home-arprt:8080` through a TLS proxy. Preserve the public prefix
   by default; set `byos.proxyStripsPrefix: true` if the proxy strips exactly that
   prefix. See the [Gateway example](examples/networking/envoy-gateway/README.md).

### Pairing a device

The public resources are `ArprtDevice`, `ArprtScreen` and `ArprtPlaylist` in
`arprt.dayflower.github.io/v1alpha1`. Examples use `arprt` for both namespace and
external URL prefix. These are independent: device URLs are
`<publicBaseURL>/devices/<namespace>/<device-name>`.

1. For these examples, download and extract the selected release's source archive
   from [Releases](https://github.com/dayflower/arprt/releases), then run the
   following commands from its root. Install the minimal GET renderer and screen
   outside the Helm release:

   ```sh
   kubectl -n arprt create configmap example-renderer \
     --from-file=renderer.py=examples/renderers/http/gray-bands/renderer.py
   kubectl -n arprt apply --validate=strict -f examples/renderers/http/gray-bands/renderer.yaml \
     -f examples/renderers/http/gray-bands/screen.yaml
   kubectl -n arprt rollout status deployment/example-renderer
   ```

2. The selected auth entry declares `living-room-auth` without key data. Setup
   generates a missing `apiKey` and reuses a valid key. Keep generated keys out
   of values and Git. For other auth Secret names, list each name explicitly in
   `credentials.authSecrets`; use `create: false` for an external Secret.
3. Create a device. The default sample learns its MAC during first setup and
   assigns the `photo` GET screen:

   ```sh
   kubectl -n arprt apply --validate=strict -f examples/custom-resources/device.yaml
   ```

   [device-inline.yaml](examples/custom-resources/device-inline.yaml) and
   [device-secret.yaml](examples/custom-resources/device-secret.yaml) are alternatives for
   the same device. Choose the MAC mode before creation; changing it requires
   replacing the device. For a Secret identity source, provision it externally
   and add its name to `credentials.identitySecrets` for named read permission.
   See [identity and credentials](notes/OPERATIONS.md#hardware-identity).
4. Set TRMNL's **Custom Server URL**, without a trailing slash, to:

   ```text
   https://byos.example.com/arprt/devices/arprt/living-room
   ```

   Firmware appends `/api/setup` and `/api/display`. Setup returns the saved key
   and an anonymous calibration PNG. Setup stays enabled by default; repeated
   setup for the registered MAC reuses the key. No pairing rollout is needed.
5. Confirm four gray bands on the device and inspect status:

   ```sh
   kubectl -n arprt get arprtdevices,arprtscreens
   kubectl -n arprt get arprtdevice living-room -o yaml
   ```

Preserve `ID`/`Access-Token` headers and avoid logging them or setup response
bodies. Generated image URLs use the configured public origin and exact device
base path; forwarded headers cannot change them. Keep the image route free of
redirects/compression. See [PROTOCOL](notes/PROTOCOL.md#routes-and-authentication)
for firmware constraints. For compatible upgrades, backup and retained-resource
recovery, follow [OPERATIONS](notes/OPERATIONS.md#helm-controller-state).

### Separate CRD management

The quickstart's CRDs belong to release `home`. To manage schemas independently,
install the CRD chart as its own release before installing the controller:

```sh
helm install arprt-crds oci://ghcr.io/dayflower/charts/arprt-crds \
  --version <crd-chart-version> --namespace arprt --create-namespace --wait
```

Select the CRD chart version listed for the controller release; the two chart
versions may differ. Add this to the controller's private values before its
first installation:

```yaml
crds:
  enabled: false
```

Then install the controller with the quickstart's Helm command. Keep that value
for every controller upgrade and reinstall. Controller operations leave the
independently owned CRDs unchanged; compatible schema upgrades are a separate
operator action. Changing the dependency flag on an existing release does not
transfer CRD ownership. See
[CRD lifecycle operations](notes/OPERATIONS.md#helm-managed-crds) and
[compatible upgrades](notes/OPERATIONS.md#compatible-upgrades).

### YAML-managed CRDs

For a fresh installation with CRDs managed by `kubectl` or GitOps, use a release
that provides `crds.yaml` and `crds.yaml.sha256` assets. The bundle contains all
three CRDs, matches that release's CRD chart schemas, and has no Helm ownership
metadata. Download both assets from the same controller tag:

```sh
tag='<controller-release-tag>'
base="https://github.com/dayflower/arprt/releases/download/$tag"
curl --fail --location --output crds.yaml "$base/crds.yaml"
curl --fail --location --output crds.yaml.sha256 "$base/crds.yaml.sha256"
sha256sum --check crds.yaml.sha256
kubectl apply --server-side --field-manager=arprt-crds -f crds.yaml
kubectl wait --for=condition=Established --timeout=60s \
  crd/arprtdevices.arprt.dayflower.github.io \
  crd/arprtplaylists.arprt.dayflower.github.io \
  crd/arprtscreens.arprt.dayflower.github.io
```

Set `crds.enabled: false` in the controller's private values before its first
installation, then use the quickstart's Helm command with the chart version from
the same release. Keep this setting for upgrades and reinstalls. Apply compatible
schema updates separately before upgrading the controller; see
[YAML CRD operations](notes/OPERATIONS.md#yaml-managed-crds). Moving existing
Helm-owned CRDs to this mode is outside the tested installation path.

## Dashboard

The optional read-only dashboard shows registered devices, assignments,
communication/delivery/rendering problems, saved telemetry and previews of the
last recorded issued images. Its English UI is embedded in the controller;
no frontend build or separate assets are required.

Example layouts with synthetic data:

![Desktop device dashboard](notes/images/dashboard-desktop.png)

<details>
<summary>Mobile layout</summary>

![Mobile device dashboard](notes/images/dashboard-mobile.png)

</details>

Add this to your private Helm values and apply a chart upgrade:

```yaml
dashboard:
  enabled: true
```

For release `home` in namespace `arprt`, open a local tunnel:

```sh
kubectl -n arprt port-forward deployment/home-arprt 8083:8083
```

Open `http://127.0.0.1:8083/`. To serve the UI and API under a subpath, set
`dashboard.basePath: /dashboard/` and open `http://127.0.0.1:8083/dashboard/`.
The dashboard is disabled by default and uses a separate listener; the BYOS
Service exposes only device traffic. The dashboard
has no built-in authentication. Keep access restricted to operators and use an
authenticating proxy if exposing it externally. See
[dashboard operations](notes/OPERATIONS.md#dashboard) for the observation,
retention and restart behavior.

## Security and support boundary

The historically verified physical baseline is
**TRMNL OG / firmware 1.8.17 / 800 × 480 gray4** on Linux,
Kubernetes **1.36.0+ within minor 1.36**, one namespace and one active controller.
Use a POSIX filesystem RWO PVC with same-node renderer mounts, atomic rename,
fsync and advisory locking. The supplied Deployment runs as UID/GID 1000 with
Recreate rollout and namespace-scoped RBAC. Job mode rejects RWOP, RWX, block
volumes and subtree mounts. Other devices/firmware, Kubernetes minors, storage
backends, multiple active replicas and multi-node failover are unverified.

Release preparation and publication use software validation and do not include
physical-device testing. Publishing an image or chart does not extend the
recorded hardware verification below.

The image-free response probe was observed on TRMNL OG / firmware 1.8.17.
Physical acceptance of scheduled Sleep overlays on that combination is pending.
See [device sleep](notes/OPERATIONS.md#device-sleep).

Runtime model profiles include OG and reTerminal E1001–E1004 with gray4, gray16
and Spectra 6 outputs. These profiles are source reviewed and software tested;
full physical acceptance remains pending. E1002 has
[initial six-color and delivery observations](notes/DEVELOP.md#image-processing-physical-observations).
Remaining hardware sessions are tracked in
[physical checks](notes/DEVELOP.md#remaining-image-processing-physical-checks).
Native four-bit gray4 output assumes corrected firmware expansion: physical
testing confirmed corrupted grayscale on OG / 1.8.17. Normal builds temporarily
use two-bit gray4 for all four shades; the four-bit path remains behind a
[build flag](notes/DEVELOP.md#temporary-gray4-encoding-switch) pending firmware
migration. The temporary mode accepts the historical two-bit color-count bug.
See [profile defaults](notes/DESIGN.md#firmware-evidence-and-profiles)
and [Device display overrides](notes/OPERATIONS.md#display-overrides). Firmware
versions do not gate target resolution; overrides do not expand verified support.

Use TLS outside a trusted LAN, preserve device authentication headers, and grant
screen write access only to trusted operators: screen authors can select HTTP
endpoints, run containers and reference renderer Secrets. Network isolation is
operator-managed. Keep real hostnames, registry addresses, MACs and keys in private
configuration. See [operational security](notes/OPERATIONS.md#network-and-namespace-trust)
and [dated acceptance evidence](notes/DEVELOP.md#recorded-acceptance-baseline).

## Custom resources

See the [API overview](notes/API.md) for the three resource kinds, their
relationships and a minimal example, and the [API reference](notes/API_REFERENCE.md)
for generated field descriptions, defaults and constraints.

## Hardware identity

Use a direct `hardwareID`, a same-namespace `hardwareIDSecretRef`, or omit both
for first-setup registration. The options are mutually exclusive. Source selection,
literal MAC and reference name/key are immutable; changing hardware requires a
replacement device. A missing/invalid identity Secret never enables automatic
learning. MACs must be unique within the namespace. See
[identity configuration](notes/OPERATIONS.md#hardware-identity) for YAML and recovery.

## Setup and credentials

The device and its named auth Secret must exist before setup. Setup generates
only an absent key; it never replaces an existing empty/invalid value. It stays
enabled by default and can be disabled with `byos.setupEnabled: false` in Helm
values. Key rotation requires setup again on the device. Back up live auth
Secrets with the PVC and CRs;
see [GitOps and rotation](notes/OPERATIONS.md#setup-and-credentials).

## Renderer contract

| Source | Input and use |
| --- | --- |
| HTTP GET | Display target only; suitable for device-independent screens and fresh reuse |
| HTTP POST | Render Context with current device observations; suitable for device-status screens |
| Job | Immutable Context file plus image output path; suitable for an existing container CLI |

Renderers can return general PNG inputs, including RGB, alpha and APNG default
images. The controller normalizes to the resolved Device display using Screen
`imageProcessing.resizeMode` (`contain`/`stretch`) and `imageProcessing.dithering`
(`atkinson`/`floyd-steinberg`/`stucki`/`bayer`/`none`); defaults are contain/Atkinson.
For Spectra 6 normalization, `imageProcessing.spectra6Palette: waveshare-7.3-v2`
opts into measured color matching independently of dithering.
Compatible renderer bytes and dithering are preserved. Optional bitmap overlays
are drawn afterwards. Generated gray4 temporarily uses native two-bit PNG;
the opt-in four-bit build assumes corrected firmware expansion and has not been
physically accepted. The historical OG / 1.8.17 baseline does not validate it.
Jobs can opt into renderer-owned JSON state with `source.job.state`. State advances
once when a selected candidate is committed for display delivery; rendering,
replay and PNG downloads do not advance it. Definition changes reset state
conservatively. See the [state contract](notes/PROTOCOL.md#renderer-state-json),
the [cursor input/output example](notes/RENDERERS.md#cursor-input-and-output-example)
and [storage recovery requirements](notes/OPERATIONS.md#recovery-and-troubleshooting).

GET freshness and Scheduled Job execution use `refreshInterval`; POST and
OnDemand Jobs forbid it. Job `executionMode` defaults to `Scheduled`; opt-in
`OnDemand` renders on each independent single-screen display with current
observations, sharing concurrent requests. Its `timeout` defaults to `5s`
(integer `1s`–`10s`), within a fixed 10-second render budget and 13-second
application deadline. See the separate
[real-container and physical acceptance checks](notes/DEVELOP.md#on-demand-job-acceptance);
startup within these budgets depends on the selected image and environment.
OnDemand/Skip delivery and timer/manual-wake pending behavior were confirmed
on OG and E1002 reporting official TRMNL firmware 1.8.17; this does not establish
acceptance for other firmware, images or startup conditions.
See the [OnDemand example and limits](notes/RENDERERS.md#job-example-and-container-requirements). Device
polling is independent. Failures can serve compatible stale output, while an
initial missing image returns pending. Firmware can retain the previous image
on a normal timer wake, but may show its Friendly ID screen after a manual or
power wake; see [pending behavior](notes/PROTOCOL.md#responses-and-polling).
See [RENDERERS](notes/RENDERERS.md) for installation/execution examples and
[PROTOCOL](notes/PROTOCOL.md#png-contract) for exact image requirements.
See [Renderers](#renderers) for options maintained by the ARPRT project.

## Display overlays

A Screen can add its original render timestamp and current battery/Wi-Fi icons:

```yaml
spec:
  overlay:
    enabled: true
    items: [timestamp, battery, wifi]  # omitted means all; [] means none
    cycleCorners: true               # omit position when cycling
```

A complete Screen example is in [screen-overlay.yaml](examples/custom-resources/screen-overlay.yaml).
Fixed mode defaults to top-right; `position` also accepts bottom-right,
bottom-left and top-left. Optional positive `scale` overrides automatic integer
scaling. Placement uses `ArprtDevice.spec.display.safeAreaInsets`:

```yaml
spec:
  display:
    safeAreaInsets:
      top: 4
      bottom: 8
      left: 12
      right: 16
```

These are logical viewing pixels, independent of overlay scale. Omitted edges
mean zero. The padded overlay row must fit inside the resulting rectangle;
white background extends to the adjoining screen edges. Renderers also receive
this recommendation and choose whether to keep their content inside it. Photos
can fill the entire canvas while charts keep labels visible. See the
[safe-area contract](notes/PROTOCOL.md#safe-area).

The content row has a fixed 2px white padding on all
four sides, scaled with the bitmaps. Timestamp displays `↻ YYYY-MM-DD HH:mm` for the image generation
time, using the 12×18 Home Video bitmap font; icons use matching 18×18 cells.
Wi-Fi strength appears as four rising vertical bars, with more bars filled for
stronger reception. Set `display.overlayTimeZone` in Helm values to an IANA name
(default UTC).
Missing current measurements hide their icons; stored telemetry does not fill
missing overlay inputs. Only a valid current charging state selects a charging
mark; USB connection does not imply charging. OG / 1.8.17 supplies neither power
flag. Replay keeps its already committed image. See
[OVERLAYS](notes/OVERLAYS.md), [renderer usage](notes/RENDERERS.md#controller-display-overlays)
and [operations](notes/OPERATIONS.md#runtime-configuration).
Software compositing checks and physical-device readability/orientation checks
are described separately in [DEVELOP](notes/DEVELOP.md#physical-device-regression).

## Playlists and automatic discovery

Use `screenRef` for one screen, `playlistRef` for an ordered list, or omit both
for name-sorted discovery in the device namespace. GET, POST and Job can be mixed.
For example:

```yaml
apiVersion: arprt.dayflower.github.io/v1alpha1
kind: ArprtPlaylist
metadata:
  name: living-room
spec:
  screens:
    - name: photo
    - name: device-status
    - name: photo
    - name: weather
```

Set `spec.playlistRef.name` to `living-room` and remove `screenRef`.
See [playlist](examples/custom-resources/playlist.yaml),
[playlist device](examples/custom-resources/device-playlist.yaml) and
[discovery device](examples/custom-resources/device-discovery.yaml) samples.
Playlists contain 1–64 ordered entries and may repeat screen names; discovery
uses the first 64 screens. The example cycles `photo → device-status → photo →
weather`; each occurrence is a separate turn.
Missing playlist entries are skipped. No eligible screens means pending.

Playlist `failurePolicy` defaults to `Hold`. Hold and discovery advance after a
successful image response, including compatible stale output; an entry with no
valid image holds its turn. Set `failurePolicy: Skip` to try each candidate at
most once until a fresh image succeeds, without stale fallback. Skip-only
`renderTimeout` defaults to `10s` (integer `1s`–`10s`) for all candidates from
request admission. All failures or budget expiry return pending and preserve
the last successful turn; the next new turn starts after the successful entry.
Repeated occurrences are separate candidates, sharing the same total timeout.
See the [mixed Skip example](examples/custom-resources/playlist-skip.yaml).

Early polls within the configured device-refresh window replay the same image,
including across restart;
POST and OnDemand render on a new turn. Equivalent concurrent Skip requests
share exploration and one turn; replay starts no Job. A single `screenRef`
retains per-request POST/OnDemand rendering.
Repeated entries share GET cache and Scheduled work per Screen/Device pair;
Scheduled Jobs do not multiply with occurrences. A new occurrence can return the
same image and filename. Changes to order, occurrence count, UID or reference
availability reset to the first eligible entry; rendering edits preserve position. See
[assignment and replay](notes/DESIGN.md#rendering-and-assignment) for full semantics.

## Documentation

| Task | Guide |
| --- | --- |
| Browse API configuration, renderer and networking examples | [Examples](examples/README.md) |
| Configure, monitor, size, back up or troubleshoot | [OPERATIONS](notes/OPERATIONS.md) |
| Select or implement a renderer, run examples | [RENDERERS](notes/RENDERERS.md) |
| Build images, install local charts, generate, test or review acceptance evidence | [DEVELOP](notes/DEVELOP.md) |
| Change rendering, authentication, persistence or GC | [DESIGN](notes/DESIGN.md) |
| Change BYOS, Render Context or image compatibility | [PROTOCOL](notes/PROTOCOL.md) |

## License

This project is licensed under the [MIT License](LICENSE).
