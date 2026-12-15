package hostinfo

import "testing"

func TestDetectProvider(t *testing.T) {
	cases := []struct {
		dmi      map[string]string
		id, name string
	}{
		{map[string]string{"sys_vendor": "Amazon EC2", "product_name": "t4g.medium"}, "aws", "AWS"},
		{map[string]string{"sys_vendor": "Xen", "bios_vendor": "Amazon EC2"}, "aws", "AWS"},
		{map[string]string{"sys_vendor": "Google", "product_name": "Google Compute Engine"}, "gcp", "Google Cloud"},
		{map[string]string{"sys_vendor": "Microsoft Corporation", "chassis_asset_tag": "7783-7084-3265-9085-8269-3286-77"}, "azure", "Azure"},
		{map[string]string{"sys_vendor": "DigitalOcean", "product_name": "Droplet"}, "digitalocean", "DigitalOcean"},
		{map[string]string{"sys_vendor": "Hetzner", "product_name": "vServer"}, "hetzner", "Hetzner"},
		{map[string]string{"sys_vendor": "QEMU", "chassis_asset_tag": "OracleCloud.com"}, "oracle", "Oracle Cloud"},
		{map[string]string{"sys_vendor": "Apple Inc.", "product_name": "Apple Virtualization Generic Platform"}, "mac", "A virtual machine on a Mac"},
		{map[string]string{"sys_vendor": "Dell Inc.", "product_name": "PowerEdge R650"}, "", "Dell Inc. PowerEdge R650"},
		{map[string]string{"board_vendor": "ASUSTeK"}, "", "ASUSTeK"},
		{map[string]string{}, "", ""},
	}
	for _, c := range cases {
		id, name := detectProvider(func(k string) string { return c.dmi[k] })
		if id != c.id || name != c.name {
			t.Errorf("%v: got %q %q, want %q %q", c.dmi, id, name, c.id, c.name)
		}
	}
}
