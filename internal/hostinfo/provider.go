package hostinfo

import (
	"os"
	"strings"
)

const dmiDir = "/sys/class/dmi/id/"

type providerRule struct {
	id, name string
	match    func(d dmi) bool
}

type dmi struct {
	sysVendor, productName, boardVendor, biosVendor, chassisAssetTag string
}

var providerRules = []providerRule{
	{"aws", "AWS", func(d dmi) bool {
		return strings.HasPrefix(d.sysVendor, "Amazon") || strings.HasPrefix(d.biosVendor, "Amazon")
	}},
	{"gcp", "Google Cloud", func(d dmi) bool {
		return strings.Contains(d.productName, "Google Compute Engine") || d.sysVendor == "Google"
	}},
	{"azure", "Azure", func(d dmi) bool { return d.chassisAssetTag == "7783-7084-3265-9085-8269-3286-77" }},
	{"digitalocean", "DigitalOcean", func(d dmi) bool { return d.sysVendor == "DigitalOcean" }},
	{"hetzner", "Hetzner", func(d dmi) bool { return d.sysVendor == "Hetzner" }},
	{"oracle", "Oracle Cloud", func(d dmi) bool { return d.chassisAssetTag == "OracleCloud.com" }},
	{"vultr", "Vultr", func(d dmi) bool { return d.sysVendor == "Vultr" }},
	{"linode", "Akamai Cloud", func(d dmi) bool { return d.sysVendor == "Linode" || d.sysVendor == "Akamai" }},
	{"scaleway", "Scaleway", func(d dmi) bool { return d.sysVendor == "Scaleway" }},
	{"alibaba", "Alibaba Cloud", func(d dmi) bool { return strings.HasPrefix(d.sysVendor, "Alibaba Cloud") }},
	{"upcloud", "UpCloud", func(d dmi) bool { return d.sysVendor == "UpCloud" }},
	{"ovh", "OVHcloud", func(d dmi) bool { return strings.HasPrefix(d.sysVendor, "OVH") }},
	{"mac", "A virtual machine on a Mac", func(d dmi) bool {
		return d.sysVendor == "Apple Inc." && strings.Contains(d.productName, "Virtualization")
	}},
}

func readDMI(name string) string {
	b, err := os.ReadFile(dmiDir + name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func detectProvider(read func(string) string) (id, name string) {
	d := dmi{
		sysVendor:       read("sys_vendor"),
		productName:     read("product_name"),
		boardVendor:     read("board_vendor"),
		biosVendor:      read("bios_vendor"),
		chassisAssetTag: read("chassis_asset_tag"),
	}
	for _, r := range providerRules {
		if r.match(d) {
			return r.id, r.name
		}
	}
	vendor := d.sysVendor
	if vendor == "" {
		vendor = d.boardVendor
	}
	return "", strings.TrimSpace(vendor + " " + d.productName)
}
