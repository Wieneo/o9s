package fakecloud

// Fixture IDs referenced by tests.
var (
	NetPublic  = ID("network/public")
	NetPrivate = ID("network/private")
	NetMgmt    = ID("network/lb-mgmt-net")
	SubPublic  = ID("subnet/public")
	SubPrivate = ID("subnet/private")
	SubPrivV6  = ID("subnet/private-v6")
	SubMgmt    = ID("subnet/lb-mgmt")
	Router1    = ID("router/router1")

	SGDefault = ID("sg/default")
	SGWeb     = ID("sg/web")
	SGMgmt    = ID("sg/lb-mgmt")

	FlavorSmall   = ID("flavor/m1.small")
	FlavorMedium  = ID("flavor/m1.medium")
	FlavorAmphora = ID("flavor/amphora")
	ImageUbuntu   = ID("image/ubuntu")
	ImageAmphora  = ID("image/amphora")

	ServerWeb1 = ID("server/web-1")
	ServerWeb2 = ID("server/web-2")
	ServerDB1  = ID("server/db-1")
	ServerAmp1 = ID("server/amphora-1")
	ServerAmp2 = ID("server/amphora-2")

	PortWeb1     = ID("port/web-1")
	PortWeb2     = ID("port/web-2")
	PortDB1      = ID("port/db-1")
	PortRouterIF = ID("port/router-if")
	PortRouterGW = ID("port/router-gw")
	PortVIP      = ID("port/vip")
	PortDHCP     = ID("port/dhcp")
	PortAmp1Mgmt = ID("port/amp1-mgmt")
	PortAmp1VRRP = ID("port/amp1-vrrp")
	PortAmp2Mgmt = ID("port/amp2-mgmt")
	PortAmp2VRRP = ID("port/amp2-vrrp")

	FIPWeb1   = ID("fip/web-1")
	FIPVIP    = ID("fip/vip")
	FIPUnused = ID("fip/unused")

	LBWeb      = ID("lb/web-lb")
	LBBroken   = ID("lb/broken-lb")
	Listener80 = ID("listener/http-80")
	PoolWeb    = ID("pool/web-pool")
	MemberWeb1 = ID("member/web-1")
	MemberWeb2 = ID("member/web-2")
	MonitorWeb = ID("hm/web")
	Amphora1   = ID("amphora/1")
	Amphora2   = ID("amphora/2")
	Amphora3   = ID("amphora/3") // compute instance is gone: dangling reference
	ServerGone = ID("server/deleted-amphora")

	// Leftovers for :orphans.
	SGUnused       = ID("sg/old-unused")
	RouterIdle     = ID("router/idle")
	PortOrphan     = ID("port/orphan")
	PortKeepalived = ID("port/keepalived-vip") // reserved VIP used via allowed-address-pairs
	PortGoneServer = ID("port/gone-server")

	// A Gardener shoot "demo/testing" and leftovers of a deleted shoot.
	Shoot        = "shoot--demo--testing"
	ShootGone    = "shoot--demo--old-cluster"
	NetShoot     = ID("network/shoot")
	SubShoot     = ID("subnet/shoot")
	RouterShoot  = ID("router/shoot")
	PortShootIF  = ID("port/shoot-router-if")
	PortShootGW  = ID("port/shoot-router-gw")
	ServerNode   = ID("server/shoot-node")
	PortNode     = ID("port/shoot-node")
	VolNodeRoot  = ID("volume/shoot-node-root")
	VolPVC       = ID("volume/shoot-pvc")
	LBShoot      = ID("lb/shoot-ingress")
	PortShootVIP = ID("port/shoot-vip")
	FIPShootLB   = ID("fip/shoot-lb")

	// Stuck Cinder objects.
	VolStuck  = ID("volume/stuck-detaching")
	SnapStuck = ID("snapshot/stuck-deleting")

	// Keystone users that show up in server histories.
	UserDemo    = "u-demo"
	UserOncall  = ID("user/oncall")
	UserAdmin   = ID("user/admin")
	UserOctavia = ID("user/octavia")

	// Cinder: in-use on web-1; Nova's web-1 does not have it.
	VolStale = ID("volume/logs-1")

	VolData    = ID("volume/data-1")
	VolDBRoot  = ID("volume/db-root")
	VolScratch = ID("volume/scratch")
	SnapData   = ID("snapshot/data-1")
)

const (
	tsActions = "2006-01-02T15:04:05.000000" // Nova instance actions: no zone
	tsNova    = "2026-10-01T09:30:00Z"
	tsOctavia = "2026-10-01T09:30:00"
	tsCinder  = "2026-10-01T09:30:00.000000"
)

func fixtures() map[string][]map[string]any {
	d := map[string][]map[string]any{}
	add := func(coll string, items ...map[string]any) { d[coll] = append(d[coll], items...) }

	add("projects",
		map[string]any{"id": ProjectDemo, "name": "demo", "domain_id": "default", "enabled": true, "description": "Demo project"},
		map[string]any{"id": ProjectService, "name": "service", "domain_id": "default", "enabled": true, "description": "Octavia service project"},
	)

	network := func(id, name, project string, external, shared bool, subnets ...string) map[string]any {
		return map[string]any{"id": id, "name": name, "project_id": project, "tenant_id": project, "status": "ACTIVE",
			"admin_state_up": true, "router:external": external, "shared": shared, "subnets": anys(subnets),
			"provider:network_type": "vxlan", "provider:segmentation_id": 1000 + len(name), "mtu": 1450, "created_at": tsNova}
	}
	add("networks",
		network(NetPublic, "public", ProjectService, true, false, SubPublic),
		network(NetPrivate, "private", ProjectDemo, false, false, SubPrivate, SubPrivV6),
		network(NetMgmt, "lb-mgmt-net", ProjectService, false, false, SubMgmt),
		network(NetShoot, Shoot, ProjectDemo, false, false, SubShoot),
	)
	subnet := func(id, name, net, project, cidr, gw string) map[string]any {
		return map[string]any{"id": id, "name": name, "network_id": net, "project_id": project, "tenant_id": project,
			"cidr": cidr, "gateway_ip": gw, "ip_version": 4, "enable_dhcp": true, "created_at": tsNova}
	}
	add("subnets",
		subnet(SubPublic, "public-subnet", NetPublic, ProjectService, "203.0.113.0/24", "203.0.113.1"),
		subnet(SubPrivate, "private-subnet", NetPrivate, ProjectDemo, "10.0.0.0/24", "10.0.0.1"),
		subnet(SubPrivV6, "private-v6", NetPrivate, ProjectDemo, "fd00::/64", "fd00::1"),
		subnet(SubMgmt, "lb-mgmt-subnet", NetMgmt, ProjectService, "172.16.0.0/22", "172.16.0.1"),
		subnet(SubShoot, Shoot, NetShoot, ProjectDemo, "10.250.0.0/16", "10.250.0.1"),
	)

	router := func(id, name, gwIP string) map[string]any {
		gw := map[string]any{}
		if gwIP != "" {
			gw = map[string]any{"network_id": NetPublic, "enable_snat": true,
				"external_fixed_ips": []any{map[string]any{"subnet_id": SubPublic, "ip_address": gwIP}}}
		}
		return map[string]any{"id": id, "name": name, "project_id": ProjectDemo, "tenant_id": ProjectDemo,
			"status": "ACTIVE", "admin_state_up": true, "created_at": tsNova, "external_gateway_info": gw}
	}
	add("routers", router(Router1, "router1", "203.0.113.2"), router(RouterIdle, "idle-router", ""), router(RouterShoot, Shoot, "203.0.113.3"))

	rule := func(id, dir, proto string, port int, remoteGroup string) map[string]any {
		return map[string]any{"id": id, "direction": dir, "ethertype": "IPv4", "protocol": proto,
			"port_range_min": port, "port_range_max": port, "remote_group_id": remoteGroup, "remote_ip_prefix": "0.0.0.0/0"}
	}
	add("security_groups",
		map[string]any{"id": SGDefault, "name": "default", "project_id": ProjectDemo, "tenant_id": ProjectDemo, "description": "Default security group",
			"stateful": true, "created_at": tsNova, "security_group_rules": []any{rule(ID("rule/d1"), "ingress", "", 0, SGDefault)}},
		map[string]any{"id": SGWeb, "name": "web", "project_id": ProjectDemo, "tenant_id": ProjectDemo, "description": "HTTP(S) from anywhere",
			"stateful": true, "created_at": tsNova, "security_group_rules": []any{
				rule(ID("rule/w1"), "ingress", "tcp", 80, ""), rule(ID("rule/w2"), "ingress", "tcp", 443, ""),
				rule(ID("rule/w3"), "ingress", "tcp", 22, SGDefault)}},
		map[string]any{"id": SGMgmt, "name": "lb-mgmt-sec-grp", "project_id": ProjectService, "tenant_id": ProjectService,
			"stateful": true, "created_at": tsNova, "security_group_rules": []any{}},
		map[string]any{"id": SGUnused, "name": "old-unused", "project_id": ProjectDemo, "tenant_id": ProjectDemo, "description": "nobody uses me",
			"stateful": true, "created_at": tsNova, "security_group_rules": []any{rule(ID("rule/u1"), "ingress", "tcp", 8080, "")}},
	)

	port := func(id, name, project, net, subnet, ip, owner, device string, sgs ...string) map[string]any {
		return map[string]any{"id": id, "name": name, "project_id": project, "tenant_id": project, "network_id": net,
			"status": "ACTIVE", "admin_state_up": true, "mac_address": "fa:16:3e:" + id[0:2] + ":" + id[2:4] + ":" + id[4:6],
			"fixed_ips":    []any{map[string]any{"subnet_id": subnet, "ip_address": ip}},
			"device_owner": owner, "device_id": device, "security_groups": anys(sgs),
			"binding:host_id": "compute-07", "created_at": tsNova}
	}
	withAAP := func(p map[string]any, pairs []any) map[string]any {
		p["allowed_address_pairs"] = pairs
		return p
	}
	dualStack := func(p map[string]any) map[string]any {
		p["fixed_ips"] = append(p["fixed_ips"].([]any), map[string]any{"subnet_id": SubPrivV6, "ip_address": "fd00::99"})
		return p
	}
	nodePort := port(PortNode, "shoot--demo--testing-worker-z1-5f7c9-x2k4p", ProjectDemo, NetShoot, SubShoot, "10.250.0.5", "compute:az1", ServerNode)
	nodePort["tags"] = []any{"kubernetes.io-cluster-" + Shoot, "kubernetes.io-role-node"}
	aap := []any{map[string]any{"ip_address": "10.0.0.97", "mac_address": ""}}
	vip := port(PortVIP, "octavia-lb-"+LBWeb, ProjectDemo, NetPrivate, SubPrivate, "10.0.0.30", "Octavia", "lb-"+LBWeb, SGDefault)
	vip["status"] = "DOWN" // Octavia VIP ports are never bound
	gw := port(PortRouterGW, "", "", NetPublic, SubPublic, "203.0.113.2", "network:router_gateway", Router1)
	add("ports",
		withAAP(port(PortWeb1, "", ProjectDemo, NetPrivate, SubPrivate, "10.0.0.11", "compute:nova", ServerWeb1, SGDefault, SGWeb), aap),
		port(PortWeb2, "", ProjectDemo, NetPrivate, SubPrivate, "10.0.0.12", "compute:nova", ServerWeb2, SGDefault, SGWeb),
		port(PortDB1, "", ProjectDemo, NetPrivate, SubPrivate, "10.0.0.20", "compute:nova", ServerDB1, SGDefault),
		port(PortRouterIF, "", ProjectDemo, NetPrivate, SubPrivate, "10.0.0.1", "network:router_interface", Router1),
		gw,
		vip,
		port(PortDHCP, "", ProjectDemo, NetPrivate, SubPrivate, "10.0.0.2", "network:dhcp", "dhcp-"+NetPrivate),
		port(PortAmp1Mgmt, "", ProjectService, NetMgmt, SubMgmt, "172.16.0.5", "compute:nova", ServerAmp1, SGMgmt),
		port(PortAmp1VRRP, "octavia-lb-vrrp-"+Amphora1, ProjectService, NetPrivate, SubPrivate, "10.0.0.31", "compute:nova", ServerAmp1),
		port(PortAmp2Mgmt, "", ProjectService, NetMgmt, SubMgmt, "172.16.0.6", "compute:nova", ServerAmp2, SGMgmt),
		port(PortAmp2VRRP, "octavia-lb-vrrp-"+Amphora2, ProjectService, NetPrivate, SubPrivate, "10.0.0.32", "compute:nova", ServerAmp2),
		dualStack(port(PortOrphan, "reserved-vip", ProjectDemo, NetPrivate, SubPrivate, "10.0.0.99", "", "")),
		port(PortKeepalived, "keepalived-vip", ProjectDemo, NetPrivate, SubPrivate, "10.0.0.97", "", ""),
		port(PortGoneServer, "", ProjectDemo, NetPrivate, SubPrivate, "10.0.0.98", "compute:nova", ServerGone, SGDefault),
		port(PortShootIF, "", ProjectDemo, NetShoot, SubShoot, "10.250.0.1", "network:router_interface", RouterShoot),
		port(PortShootGW, "", "", NetPublic, SubPublic, "203.0.113.3", "network:router_gateway", RouterShoot),
		port(PortShootVIP, "octavia-lb-"+LBShoot, ProjectDemo, NetShoot, SubShoot, "10.250.0.10", "Octavia", "lb-"+LBShoot),
		nodePort,
	)

	fip := func(id, ip, port, fixed, router string) map[string]any {
		status := "ACTIVE"
		if port == "" {
			status = "DOWN"
		}
		return map[string]any{"id": id, "floating_ip_address": ip, "floating_network_id": NetPublic, "port_id": port,
			"fixed_ip_address": fixed, "router_id": router, "status": status, "project_id": ProjectDemo, "tenant_id": ProjectDemo,
			"description": "", "created_at": tsNova}
	}
	add("floatingips",
		fip(FIPWeb1, "203.0.113.11", PortWeb1, "10.0.0.11", Router1),
		fip(FIPVIP, "203.0.113.30", PortVIP, "10.0.0.30", Router1),
		fip(FIPUnused, "203.0.113.50", "", "", ""),
		fip(FIPShootLB, "203.0.113.60", PortShootVIP, "10.250.0.10", RouterShoot),
	)
	d["floatingips"][2]["description"] = "Floating IP for Kubernetes external service default/old-app from cluster " + ShootGone
	d["floatingips"][3]["description"] = "Floating IP for Kubernetes external service ingress/nginx from cluster " + Shoot

	flavor := func(id, name string, vcpus, ram, disk int, public bool) map[string]any {
		return map[string]any{"id": id, "name": name, "vcpus": vcpus, "ram": ram, "disk": disk,
			"OS-FLV-EXT-DATA:ephemeral": 0, "swap": "", "os-flavor-access:is_public": public, "rxtx_factor": 1.0}
	}
	add("flavors",
		flavor(FlavorSmall, "m1.small", 1, 2048, 20, true),
		flavor(FlavorMedium, "m1.medium", 2, 4096, 40, true),
		flavor(FlavorAmphora, "amphora", 1, 1024, 3, false),
	)

	add("images",
		map[string]any{"id": ImageUbuntu, "name": "ubuntu-24.04", "status": "active", "visibility": "public", "owner": ProjectService,
			"disk_format": "qcow2", "container_format": "bare", "size": 615514112, "min_disk": 10, "min_ram": 0, "created_at": tsNova, "updated_at": tsNova},
		map[string]any{"id": ImageAmphora, "name": "amphora-x64-haproxy", "status": "active", "visibility": "private", "owner": ProjectService, "protected": true,
			"disk_format": "qcow2", "container_format": "bare", "size": 381681664, "min_disk": 2, "min_ram": 0, "created_at": tsNova, "updated_at": tsNova,
			"tags": []any{"amphora"}},
	)

	server := func(id, name, project, status string, flavorID, flavorName string, image string, nets map[string][]string, vols ...string) map[string]any {
		addrs := map[string]any{}
		for net, ips := range nets {
			var list []any
			for _, ip := range ips {
				typ := "fixed"
				if len(ip) > 4 && ip[:4] == "203." {
					typ = "floating"
				}
				list = append(list, map[string]any{"addr": ip, "version": 4, "OS-EXT-IPS:type": typ})
			}
			addrs[net] = list
		}
		var attached []any
		for _, v := range vols {
			// Root disks of boot-from-volume servers usually go with the server.
			dot := v == VolDBRoot || v == VolNodeRoot
			attached = append(attached, map[string]any{"id": v, "delete_on_termination": dot})
		}
		power := 1
		if status == "SHUTOFF" {
			power = 4
		}
		var img any = ""
		if image != "" {
			img = map[string]any{"id": image}
		}
		return map[string]any{"id": id, "name": name, "tenant_id": project, "user_id": UserDemo, "status": status,
			"created": tsNova, "updated": tsNova, "hostId": "h1",
			"flavor":     map[string]any{"original_name": flavorName, "vcpus": 1, "ram": 2048, "disk": 20, "ephemeral": 0, "swap": 0},
			"_flavor_id": flavorID,
			"image":      img, "addresses": addrs, "metadata": map[string]any{},
			"os-extended-volumes:volumes_attached": attached,
			"OS-EXT-STS:power_state":               power, "OS-EXT-STS:vm_state": map[bool]string{true: "stopped", false: "active"}[status == "SHUTOFF"],
			"OS-EXT-AZ:availability_zone": "nova", "OS-EXT-SRV-ATTR:hypervisor_hostname": "compute-07",
			"security_groups": []any{map[string]any{"name": "default"}}, "key_name": "demo-key",
		}
	}
	add("servers",
		server(ServerWeb1, "web-1", ProjectDemo, "ACTIVE", FlavorSmall, "m1.small", ImageUbuntu,
			map[string][]string{"private": {"10.0.0.11", "203.0.113.11"}}, VolData),
		server(ServerWeb2, "web-2", ProjectDemo, "ACTIVE", FlavorSmall, "m1.small", ImageUbuntu,
			map[string][]string{"private": {"10.0.0.12"}}, VolScratch), // Nova/Cinder out of sync
		server(ServerDB1, "db-1", ProjectDemo, "SHUTOFF", FlavorMedium, "m1.medium", "",
			map[string][]string{"private": {"10.0.0.20"}}, VolDBRoot),
		server(ServerAmp1, "amphora-"+Amphora1, ProjectService, "ACTIVE", FlavorAmphora, "amphora", ImageAmphora,
			map[string][]string{"lb-mgmt-net": {"172.16.0.5"}, "private": {"10.0.0.31"}}),
		server(ServerAmp2, "amphora-"+Amphora2, ProjectService, "ACTIVE", FlavorAmphora, "amphora", ImageAmphora,
			map[string][]string{"lb-mgmt-net": {"172.16.0.6"}, "private": {"10.0.0.32"}}),
		server(ServerNode, "shoot--demo--testing-worker-z1-5f7c9-x2k4p", ProjectDemo, "ACTIVE", FlavorMedium, "m1.medium", "",
			map[string][]string{Shoot: {"10.250.0.5"}}, VolNodeRoot, VolPVC),
	)
	d["servers"][5]["metadata"] = map[string]any{
		"kubernetes.io-cluster-" + Shoot: "1", "kubernetes.io-role-node": "1",
		"worker.garden.sapcloud.io-group": "worker-z1", "worker.gardener.cloud-cri-name": "containerd",
	}

	lb := func(id, name, prov, oper, vip, vipPort string) map[string]any {
		return map[string]any{"id": id, "name": name, "project_id": ProjectDemo, "provisioning_status": prov, "operating_status": oper,
			"vip_address": vip, "vip_port_id": vipPort, "vip_subnet_id": SubPrivate, "vip_network_id": NetPrivate,
			"provider": "amphora", "availability_zone": "", "admin_state_up": true, "created_at": tsOctavia, "updated_at": tsOctavia,
			"listeners": []any{}, "pools": []any{}}
	}
	add("loadbalancers",
		lb(LBWeb, "web-lb", "ACTIVE", "ONLINE", "10.0.0.30", PortVIP),
		lb(LBBroken, "broken-lb", "ERROR", "OFFLINE", "10.0.0.40", ""),
		lb(LBShoot, "kube_service_"+Shoot+"_ingress_nginx", "ACTIVE", "ONLINE", "10.250.0.10", PortShootVIP),
	)
	d["loadbalancers"][0]["listeners"] = []any{map[string]any{"id": Listener80}}
	d["loadbalancers"][0]["pools"] = []any{map[string]any{"id": PoolWeb}}
	shootLB := d["loadbalancers"][2]
	shootLB["vip_subnet_id"], shootLB["vip_network_id"] = SubShoot, NetShoot
	shootLB["provider"] = "ovn" // no amphorae
	shootLB["description"] = "Kubernetes external service ingress/nginx from cluster " + Shoot
	add("listeners", map[string]any{"id": Listener80, "name": "http-80", "project_id": ProjectDemo, "protocol": "HTTP", "protocol_port": 80,
		"default_pool_id": PoolWeb, "loadbalancers": []any{map[string]any{"id": LBWeb}}, "pools": []any{map[string]any{"id": PoolWeb}},
		"provisioning_status": "ACTIVE", "operating_status": "ONLINE", "admin_state_up": true, "_lb": LBWeb})
	add("pools", map[string]any{"id": PoolWeb, "name": "web-pool", "project_id": ProjectDemo, "protocol": "HTTP", "lb_algorithm": "ROUND_ROBIN",
		"loadbalancers": []any{map[string]any{"id": LBWeb}}, "listeners": []any{map[string]any{"id": Listener80}},
		"members": []any{map[string]any{"id": MemberWeb1}, map[string]any{"id": MemberWeb2}}, "healthmonitor_id": MonitorWeb,
		"provisioning_status": "ACTIVE", "operating_status": "ONLINE", "admin_state_up": true, "_lb": LBWeb})
	member := func(id, name, ip, oper string) map[string]any {
		return map[string]any{"id": id, "name": name, "project_id": ProjectDemo, "address": ip, "protocol_port": 80, "weight": 1,
			"subnet_id": SubPrivate, "provisioning_status": "ACTIVE", "operating_status": oper, "admin_state_up": true,
			"created_at": tsOctavia, "updated_at": tsOctavia, "_pool": PoolWeb, "_lb": LBWeb}
	}
	add("members", member(MemberWeb1, "web-1", "10.0.0.11", "ONLINE"), member(MemberWeb2, "web-2", "10.0.0.12", "ERROR"))
	add("healthmonitors", map[string]any{"id": MonitorWeb, "name": "web-hm", "project_id": ProjectDemo, "type": "HTTP", "delay": 5,
		"timeout": 3, "max_retries": 3, "max_retries_down": 3, "http_method": "GET", "url_path": "/healthz", "expected_codes": "200",
		"pools": []any{map[string]any{"id": PoolWeb}}, "provisioning_status": "ACTIVE", "operating_status": "ONLINE", "admin_state_up": true, "_lb": LBWeb})

	amp := func(id, lbID, role, compute, mgmtIP, vrrpIP, vrrpPort, haIP, haPort string) map[string]any {
		return map[string]any{"id": id, "loadbalancer_id": lbID, "compute_id": compute, "lb_network_ip": mgmtIP, "vrrp_ip": vrrpIP,
			"ha_ip": haIP, "vrrp_port_id": vrrpPort, "ha_port_id": haPort, "role": role, "status": "ALLOCATED", "vrrp_interface": "eth1",
			"vrrp_id": 1, "vrrp_priority": map[string]int{"MASTER": 100, "BACKUP": 90, "STANDALONE": 0}[role], "image_id": ImageAmphora,
			"cert_expiration": "2027-10-01T09:30:00", "cert_busy": false, "created_at": tsOctavia, "updated_at": tsOctavia}
	}
	add("amphorae",
		amp(Amphora1, LBWeb, "MASTER", ServerAmp1, "172.16.0.5", "10.0.0.31", PortAmp1VRRP, "10.0.0.30", PortVIP),
		amp(Amphora2, LBWeb, "BACKUP", ServerAmp2, "172.16.0.6", "10.0.0.32", PortAmp2VRRP, "10.0.0.30", PortVIP),
		amp(Amphora3, LBBroken, "STANDALONE", ServerGone, "172.16.0.9", "", "", "10.0.0.40", ""),
	)

	vol := func(id, name, status string, size int, bootable string, server, device string) map[string]any {
		var att []any
		if server != "" {
			att = []any{map[string]any{"id": id, "attachment_id": ID("att/" + id), "server_id": server, "volume_id": id, "device": device, "host_name": "compute-07"}}
		}
		v := map[string]any{"id": id, "name": name, "status": status, "size": size, "volume_type": "ssd", "bootable": bootable,
			"availability_zone": "nova", "attachments": att, "os-vol-tenant-attr:tenant_id": ProjectDemo, "created_at": tsCinder,
			"updated_at": tsCinder, "metadata": map[string]any{}, "encrypted": false, "multiattach": false}
		return v
	}
	root := vol(VolDBRoot, "db-root", "in-use", 40, "true", ServerDB1, "/dev/vda")
	root["volume_image_metadata"] = map[string]any{"image_id": ImageUbuntu, "image_name": "ubuntu-24.04"}
	nodeRoot := vol(VolNodeRoot, "shoot--demo--testing-worker-z1-5f7c9-x2k4p", "in-use", 50, "true", ServerNode, "/dev/vda")
	nodeRoot["metadata"] = map[string]any{"kubernetes.io-cluster-" + Shoot: "1", "kubernetes.io-role-node": "1"}
	pvc := vol(VolPVC, "pv-shoot--demo--testing-6b1f0c2e", "in-use", 10, "false", ServerNode, "/dev/vdb")
	pvc["metadata"] = map[string]any{"cinder.csi.openstack.org/cluster": Shoot,
		"csi.storage.k8s.io/pvc/namespace": "monitoring", "csi.storage.k8s.io/pvc/name": "prometheus-db",
		"csi.storage.k8s.io/pv/name": "pv-shoot--demo--testing-6b1f0c2e"}
	stuckVol := vol(VolStuck, "stuck-detaching", "detaching", 30, "false", ServerGone, "/dev/vdc")
	add("volume_types",
		map[string]any{"id": ID("type/ssd"), "name": "ssd", "is_public": true},
		map[string]any{"id": ID("type/hdd"), "name": "hdd", "is_public": true},
	)
	add("volumes",
		stuckVol,
		vol(VolData, "data-1", "in-use", 20, "false", ServerWeb1, "/dev/vdb"),
		root,
		vol(VolScratch, "scratch", "available", 100, "false", "", ""),
		vol(VolStale, "logs-1", "in-use", 50, "false", ServerWeb1, "/dev/vdc"),
		nodeRoot,
		pvc,
	)
	add("snapshots", map[string]any{"id": SnapData, "name": "data-1-nightly", "status": "available", "size": 20, "volume_id": VolData,
		"os-extended-snapshot-attributes:project_id": ProjectDemo, "created_at": tsCinder, "updated_at": tsCinder, "metadata": map[string]any{}})
	add("snapshots", map[string]any{"id": SnapStuck, "name": "db-root-before-upgrade", "status": "deleting", "size": 40, "volume_id": VolDBRoot,
		"os-extended-snapshot-attributes:project_id": ProjectDemo, "created_at": tsCinder, "updated_at": tsCinder, "metadata": map[string]any{}})

	add("users",
		map[string]any{"id": UserDemo, "name": "demo", "domain_id": "default", "enabled": true},
		map[string]any{"id": UserOncall, "name": "oncall", "domain_id": "default", "enabled": true},
		map[string]any{"id": UserAdmin, "name": "admin", "domain_id": "default", "enabled": true},
		map[string]any{"id": UserOctavia, "name": "octavia", "domain_id": "default", "enabled": true},
	)
	// Instance actions, oldest first (the fake serves them newest first).
	action := func(server, action, user, project, start, message string, events ...map[string]any) map[string]any {
		var msg any
		if message != "" {
			msg = message
		}
		return map[string]any{"action": action, "instance_uuid": server, "request_id": "req-" + ID(server+action+start),
			"user_id": user, "project_id": project, "start_time": start, "updated_at": start, "message": msg, "events": anys2(events)}
	}
	event := func(name, start, finish, result, host string, traceback any) map[string]any {
		return map[string]any{"event": name, "start_time": start, "finish_time": finish, "result": result, "host": host, "traceback": traceback}
	}
	add("instance_actions",
		action(ServerWeb1, "create", UserDemo, ProjectDemo, "2026-10-01T09:30:00.000000", "",
			event("compute__do_build_and_run_instance", "2026-10-01T09:30:02.000000", "2026-10-01T09:30:41.000000", "Success", "compute-03", nil)),
		action(ServerWeb1, "live-migration", UserAdmin, ProjectService, "2026-11-12T22:04:10.000000", "Error",
			event("compute_check_can_live_migrate_destination", "2026-11-12T22:04:11.000000", "2026-11-12T22:04:12.000000", "Success", "compute-09", nil),
			event("compute_live_migration", "2026-11-12T22:04:13.000000", "2026-11-12T22:06:58.000000", "Error", "compute-03",
				"Traceback (most recent call last):\n  ...\nnova.exception.MigrationError: Migration error: memory copy did not converge\n")),
		action(ServerWeb1, "live-migration", UserAdmin, ProjectService, "2026-11-12T22:15:30.000000", "",
			event("compute_check_can_live_migrate_destination", "2026-11-12T22:15:31.000000", "2026-11-12T22:15:31.000000", "Success", "compute-07", nil),
			event("compute_live_migration", "2026-11-12T22:15:32.000000", "2026-11-12T22:16:40.000000", "Success", "compute-03", nil),
			event("compute_post_live_migration_at_destination", "2026-11-12T22:16:40.000000", "2026-11-12T22:16:44.000000", "Success", "compute-07", nil)),
		action(ServerWeb1, "reboot", UserOncall, ProjectDemo, "2026-11-28T03:12:09.000000", "",
			event("compute_reboot_instance", "2026-11-28T03:12:10.000000", "2026-11-28T03:12:51.000000", "Success", "compute-07", nil)),
		action(ServerGone, "create", UserOctavia, ProjectService, "2026-10-01T09:30:00.000000", "",
			event("compute__do_build_and_run_instance", "2026-10-01T09:30:02.000000", "2026-10-01T09:31:15.000000", "Success", "compute-05", nil)),
		action(ServerGone, "delete", UserOctavia, ProjectService, "2026-11-20T14:47:31.000000", "",
			event("compute_terminate_instance", "2026-11-20T14:47:32.000000", "2026-11-20T14:47:39.000000", "Success", "compute-05", nil)),
	)

	return d
}

func anys2(ms []map[string]any) []any {
	out := make([]any, len(ms))
	for i, m := range ms {
		out[i] = m
	}
	return out
}

func anys(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
