# start

A start page: one HTML page of links with their icons inside and three
meters (used/total of the cluster's CPU cores, its memory and one disk). A single static
Go binary, no dependencies, no JavaScript framework; the page is built once
at start and served from memory (one request, about 40 KB gzipped).

## Config

A folder (`-config`, default `/config`) with `links.json` and the icon files
it names (svg, png, webp, jpg, gif; keep them small, they go into the page):

```json
{
  "title": "Home",
  "disk": "/mnt/hdd_huge",
  "disk_label": "RAID",
  "groups": [
    {"name": "Media", "links": [
      {"name": "Jellyfin", "href": "https://jellyfin.example/", "icon": "jellyfin.svg"}
    ]}
  ]
}
```

The config is read at start: restart after a change (in Kubernetes, a
ConfigMap with a name hash does that).

## Meters

`GET /api/stats` → `{"cpu":{"percent":…,"used":…,"total":…},"memory":{…},"disk":{…}}`
(cores for the CPU, bytes for memory and disk; the page shows "used/total").

- CPU and memory: the sum over all nodes, from the Kubernetes API with the
  pod's service account. It needs `get`/`list` on `nodes` in the core group
  and in `metrics.k8s.io`.
- Disk: `statfs` on the `disk` path (mount it read-only).

A meter that cannot be read is `null` and stays empty on the page.
