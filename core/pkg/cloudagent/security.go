package cloudagent

import (
	"fmt"
	"strings"
)

// SecurityRule checks one resource. Rules are pure functions.
type SecurityRule struct {
	ID    string
	Types []string // resource types it applies to
	Check func(r Resource, inv Inventory) []Finding
}

var world = map[string]bool{"0.0.0.0/0": true, "::/0": true, "*": true, "internet": true, "any": true}

// adminPorts are ports that must never be open to the internet.
var adminPorts = map[int]string{22: "SSH", 3389: "RDP", 3306: "MySQL", 5432: "PostgreSQL", 1433: "SQL Server", 6379: "Redis", 27017: "MongoDB", 9200: "Elasticsearch"}

func portsIn(from, to float64) []string {
	var out []string
	for p, n := range adminPorts {
		if float64(p) >= from && float64(p) <= to {
			out = append(out, fmt.Sprintf("%s (%d)", n, p))
		}
	}
	sortStrings(out)
	return out
}

func portRange(s string) (float64, float64, bool) {
	s = strings.TrimSpace(s)
	if s == "*" || s == "" {
		return 0, 65535, true
	}
	var a, b float64
	if n, _ := fmt.Sscanf(s, "%f-%f", &a, &b); n == 2 {
		return a, b, true
	}
	if n, _ := fmt.Sscanf(s, "%f", &a); n == 1 {
		return a, a, true
	}
	return 0, 0, false
}

func anyWorld(cidrs ...[]string) bool {
	for _, cs := range cidrs {
		for _, c := range cs {
			if world[strings.ToLower(strings.TrimSpace(c))] {
				return true
			}
		}
	}
	return false
}

func hasType(inv Inventory, typ, ref string) bool {
	for _, r := range inv.Resources {
		if r.Type != typ {
			continue
		}
		// ref is usually the bucket name or the resource's own address
		for _, k := range []string{"bucket", "name", "id"} {
			if ref != "" && r.s(k) == ref {
				return true
			}
		}
	}
	return false
}

// DefaultSecurityRules is the built-in rule set (CIS-style, AWS/Azure/GCP).
func DefaultSecurityRules() []SecurityRule {
	return []SecurityRule{
		// ---------------- AWS ----------------
		{ID: "SEC-AWS-SG-OPEN-ADMIN", Types: []string{"aws_security_group", "aws_security_group_rule", "aws_vpc_security_group_ingress_rule"}, Check: func(r Resource, _ Inventory) []Finding {
			type rule struct {
				from, to float64
				cidrs    []string
			}
			var rules []rule
			switch r.Type {
			case "aws_security_group":
				for _, in := range list(r.Attrs["ingress"]) {
					f, _ := in["from_port"].(float64)
					t, _ := in["to_port"].(float64)
					rules = append(rules, rule{f, t, append(strs(in["cidr_blocks"]), strs(in["ipv6_cidr_blocks"])...)})
				}
			case "aws_security_group_rule":
				if r.s("type") != "ingress" {
					return nil
				}
				f, _ := r.n("from_port")
				t, _ := r.n("to_port")
				rules = append(rules, rule{f, t, append(strs(r.Attrs["cidr_blocks"]), strs(r.Attrs["ipv6_cidr_blocks"])...)})
			default:
				f, _ := r.n("from_port")
				t, _ := r.n("to_port")
				if r.s("ip_protocol") == "-1" {
					f, t = 0, 65535
				}
				rules = append(rules, rule{f, t, []string{r.s("cidr_ipv4"), r.s("cidr_ipv6")}})
			}
			for _, x := range rules {
				if !anyWorld(x.cidrs) {
					continue
				}
				if x.from == 0 && x.to == 0 { // protocol -1, all traffic
					x.to = 65535
				}
				if ps := portsIn(x.from, x.to); len(ps) > 0 {
					return []Finding{newFinding("SEC-AWS-SG-OPEN-ADMIN", Security, Critical, r,
						"Admin or database port open to the internet",
						"Ingress from 0.0.0.0/0 allows "+strings.Join(ps, ", ")+".",
						"Limit the source to a VPN or bastion CIDR, or use AWS Systems Manager Session Manager instead of open SSH/RDP.")}
				}
			}
			return nil
		}},
		{ID: "SEC-AWS-S3-PUBLIC", Types: []string{"aws_s3_bucket", "aws_s3_bucket_acl", "aws_s3_bucket_public_access_block"}, Check: func(r Resource, inv Inventory) []Finding {
			switch r.Type {
			case "aws_s3_bucket", "aws_s3_bucket_acl":
				acl := r.s("acl")
				if acl == "public-read" || acl == "public-read-write" || acl == "authenticated-read" {
					return []Finding{newFinding("SEC-AWS-S3-PUBLIC", Security, Critical, r, "S3 bucket is publicly readable", "The bucket ACL is "+acl+".", "Set the ACL to private and serve public content through CloudFront with origin access control.")}
				}
			case "aws_s3_bucket_public_access_block":
				for _, k := range []string{"block_public_acls", "block_public_policy", "ignore_public_acls", "restrict_public_buckets"} {
					if v, set := r.b(k); set && !v {
						return []Finding{newFinding("SEC-AWS-S3-PUBLIC", Security, High, r, "S3 public access block is switched off", k+" is false.", "Turn on all four public access block settings.")}
					}
				}
			}
			return nil
		}},
		{ID: "SEC-AWS-S3-ENCRYPTION", Types: []string{"aws_s3_bucket"}, Check: func(r Resource, inv Inventory) []Finding {
			if len(list(r.Attrs["server_side_encryption_configuration"])) > 0 || hasType(inv, "aws_s3_bucket_server_side_encryption_configuration", r.s("bucket")) {
				return nil
			}
			if hasEncryptionFor(inv, r) {
				return nil
			}
			return []Finding{newFinding("SEC-AWS-S3-ENCRYPTION", Security, Medium, r, "S3 bucket has no customer-managed encryption", "No server-side encryption configuration is declared for this bucket.", "Add aws_s3_bucket_server_side_encryption_configuration with SSE-KMS.")}
		}},
		{ID: "SEC-AWS-RDS-PUBLIC", Types: []string{"aws_db_instance", "aws_rds_cluster_instance"}, Check: func(r Resource, _ Inventory) []Finding {
			if v, _ := r.b("publicly_accessible"); v {
				return []Finding{newFinding("SEC-AWS-RDS-PUBLIC", Security, Critical, r, "Database is reachable from the internet", "publicly_accessible is true.", "Set publicly_accessible = false and reach the database from private subnets only.")}
			}
			return nil
		}},
		{ID: "SEC-AWS-RDS-ENCRYPTION", Types: []string{"aws_db_instance", "aws_rds_cluster"}, Check: func(r Resource, _ Inventory) []Finding {
			if v, set := r.b("storage_encrypted"); set && !v {
				return []Finding{newFinding("SEC-AWS-RDS-ENCRYPTION", Security, High, r, "Database storage is not encrypted", "storage_encrypted is false.", "Set storage_encrypted = true with a KMS key (needs a snapshot and restore for an existing database).")}
			}
			return nil
		}},
		{ID: "SEC-AWS-EBS-ENCRYPTION", Types: []string{"aws_ebs_volume"}, Check: func(r Resource, _ Inventory) []Finding {
			if v, set := r.b("encrypted"); set && !v {
				return []Finding{newFinding("SEC-AWS-EBS-ENCRYPTION", Security, Medium, r, "EBS volume is not encrypted", "encrypted is false.", "Set encrypted = true, or turn on EBS encryption by default for the account.")}
			}
			return nil
		}},
		{ID: "SEC-AWS-IAM-WILDCARD", Types: []string{"aws_iam_policy", "aws_iam_role_policy", "aws_iam_user_policy", "aws_iam_group_policy"}, Check: func(r Resource, _ Inventory) []Finding {
			if adminPolicy(r.s("policy")) {
				return []Finding{newFinding("SEC-AWS-IAM-WILDCARD", Security, High, r, "IAM policy grants every action on every resource", "A statement allows Action \"*\" on Resource \"*\".", "Grant only the actions and resources the workload needs; generate a least-privilege policy from CloudTrail with IAM Access Analyzer.")}
			}
			return nil
		}},
		{ID: "SEC-AWS-EC2-IMDSV1", Types: []string{"aws_instance", "aws_launch_template"}, Check: func(r Resource, _ Inventory) []Finding {
			for _, m := range list(r.Attrs["metadata_options"]) {
				if str(m["http_tokens"]) == "required" {
					return nil
				}
			}
			return []Finding{newFinding("SEC-AWS-EC2-IMDSV1", Security, Medium, r, "Instance metadata allows IMDSv1", "metadata_options.http_tokens is not \"required\".", "Set metadata_options { http_tokens = \"required\" } to stop SSRF credential theft.")}
		}},
		{ID: "SEC-AWS-CLOUDTRAIL", Types: []string{"aws_cloudtrail"}, Check: func(r Resource, _ Inventory) []Finding {
			var out []Finding
			if v, set := r.b("enable_log_file_validation"); set && !v || !set {
				out = append(out, newFinding("SEC-AWS-CLOUDTRAIL", Security, Medium, r, "CloudTrail log file validation is off", "enable_log_file_validation is not true.", "Set enable_log_file_validation = true so tampering with audit logs is detectable."))
			}
			return out
		}},
		// ---------------- Azure ----------------
		{ID: "SEC-AZ-NSG-OPEN-ADMIN", Types: []string{"azurerm_network_security_group", "azurerm_network_security_rule"}, Check: func(r Resource, _ Inventory) []Finding {
			rules := list(r.Attrs["security_rule"])
			if r.Type == "azurerm_network_security_rule" {
				rules = []map[string]any{r.Attrs}
			}
			for _, x := range rules {
				if !strings.EqualFold(str(x["direction"]), "Inbound") || !strings.EqualFold(str(x["access"]), "Allow") {
					continue
				}
				src := append(strs(x["source_address_prefixes"]), str(x["source_address_prefix"]))
				if !anyWorld(src) {
					continue
				}
				ranges := append(strs(x["destination_port_ranges"]), str(x["destination_port_range"]))
				for _, pr := range ranges {
					if pr == "" {
						continue
					}
					if f, t, ok := portRange(pr); ok {
						if ps := portsIn(f, t); len(ps) > 0 {
							return []Finding{newFinding("SEC-AZ-NSG-OPEN-ADMIN", Security, Critical, r, "Admin or database port open to the internet", "An inbound Allow rule from the internet covers "+strings.Join(ps, ", ")+".", "Restrict the source prefix and use Azure Bastion or just-in-time VM access.")}
						}
					}
				}
			}
			return nil
		}},
		{ID: "SEC-AZ-STORAGE-PUBLIC", Types: []string{"azurerm_storage_account"}, Check: func(r Resource, _ Inventory) []Finding {
			var out []Finding
			if v, _ := r.b("allow_nested_items_to_be_public"); v {
				out = append(out, newFinding("SEC-AZ-STORAGE-PUBLIC", Security, High, r, "Storage account allows public blob access", "allow_nested_items_to_be_public is true.", "Set allow_nested_items_to_be_public = false and use SAS tokens or private endpoints."))
			}
			if v, set := r.b("https_traffic_only_enabled"); set && !v {
				out = append(out, newFinding("SEC-AZ-STORAGE-HTTP", Security, High, r, "Storage account accepts plain HTTP", "https_traffic_only_enabled is false.", "Set https_traffic_only_enabled = true."))
			}
			if v, set := r.b("enable_https_traffic_only"); set && !v {
				out = append(out, newFinding("SEC-AZ-STORAGE-HTTP", Security, High, r, "Storage account accepts plain HTTP", "enable_https_traffic_only is false.", "Set https_traffic_only_enabled = true."))
			}
			if tls := r.s("min_tls_version"); tls == "TLS1_0" || tls == "TLS1_1" {
				out = append(out, newFinding("SEC-AZ-STORAGE-TLS", Security, Medium, r, "Storage account allows old TLS", "min_tls_version is "+tls+".", "Set min_tls_version = \"TLS1_2\"."))
			}
			return out
		}},
		{ID: "SEC-AZ-SQL-PUBLIC", Types: []string{"azurerm_mssql_server", "azurerm_postgresql_flexible_server", "azurerm_mysql_flexible_server", "azurerm_mssql_firewall_rule", "azurerm_postgresql_flexible_server_firewall_rule"}, Check: func(r Resource, _ Inventory) []Finding {
			if strings.HasSuffix(r.Type, "_firewall_rule") {
				if r.s("start_ip_address") == "0.0.0.0" && r.s("end_ip_address") == "255.255.255.255" {
					return []Finding{newFinding("SEC-AZ-SQL-PUBLIC", Security, Critical, r, "Database firewall allows the whole internet", "The firewall rule covers 0.0.0.0 to 255.255.255.255.", "Remove the rule and use a private endpoint or a narrow client range.")}
				}
				return nil
			}
			if v, _ := r.b("public_network_access_enabled"); v {
				return []Finding{newFinding("SEC-AZ-SQL-PUBLIC", Security, High, r, "Database accepts connections from public networks", "public_network_access_enabled is true.", "Set public_network_access_enabled = false and connect through a private endpoint.")}
			}
			return nil
		}},
		{ID: "SEC-AZ-KEYVAULT-PURGE", Types: []string{"azurerm_key_vault"}, Check: func(r Resource, _ Inventory) []Finding {
			if v, _ := r.b("purge_protection_enabled"); !v {
				return []Finding{newFinding("SEC-AZ-KEYVAULT-PURGE", Security, Medium, r, "Key Vault can be purged", "purge_protection_enabled is not true, so deleted keys and secrets can be destroyed for good.", "Set purge_protection_enabled = true.")}
			}
			return nil
		}},
		// ---------------- GCP ----------------
		{ID: "SEC-GCP-FW-OPEN-ADMIN", Types: []string{"google_compute_firewall"}, Check: func(r Resource, _ Inventory) []Finding {
			if d := r.s("direction"); d != "" && d != "INGRESS" {
				return nil
			}
			if !anyWorld(strs(r.Attrs["source_ranges"])) {
				return nil
			}
			for _, a := range list(r.Attrs["allow"]) {
				ports := strs(a["ports"])
				if len(ports) == 0 {
					ports = []string{"*"}
				}
				for _, p := range ports {
					if f, t, ok := portRange(p); ok {
						if ps := portsIn(f, t); len(ps) > 0 {
							return []Finding{newFinding("SEC-GCP-FW-OPEN-ADMIN", Security, Critical, r, "Admin or database port open to the internet", "The firewall allows "+strings.Join(ps, ", ")+" from 0.0.0.0/0.", "Restrict source_ranges and use Identity-Aware Proxy TCP forwarding for SSH/RDP.")}
						}
					}
				}
			}
			return nil
		}},
		{ID: "SEC-GCP-BUCKET-PUBLIC", Types: []string{"google_storage_bucket_iam_member", "google_storage_bucket_iam_binding", "google_storage_bucket"}, Check: func(r Resource, _ Inventory) []Finding {
			if r.Type == "google_storage_bucket" {
				if v, set := r.b("uniform_bucket_level_access"); set && !v {
					return []Finding{newFinding("SEC-GCP-BUCKET-UBLA", Security, Low, r, "Bucket uses per-object ACLs", "uniform_bucket_level_access is false.", "Set uniform_bucket_level_access = true so access is controlled by IAM only.")}
				}
				return nil
			}
			members := append(strs(r.Attrs["members"]), r.s("member"))
			for _, m := range members {
				if m == "allUsers" || m == "allAuthenticatedUsers" {
					return []Finding{newFinding("SEC-GCP-BUCKET-PUBLIC", Security, Critical, r, "Bucket is public", "IAM grants "+r.s("role")+" to "+m+".", "Remove the allUsers/allAuthenticatedUsers member; serve public content through Cloud CDN with signed URLs.")}
				}
			}
			return nil
		}},
		{ID: "SEC-GCP-SQL-PUBLIC", Types: []string{"google_sql_database_instance"}, Check: func(r Resource, _ Inventory) []Finding {
			for _, s := range list(r.Attrs["settings"]) {
				for _, ip := range list(s["ip_configuration"]) {
					for _, n := range list(ip["authorized_networks"]) {
						if world[str(n["value"])] {
							return []Finding{newFinding("SEC-GCP-SQL-PUBLIC", Security, Critical, r, "Cloud SQL accepts connections from anywhere", "An authorized network is 0.0.0.0/0.", "Remove the network, set ipv4_enabled = false and use private IP or the Cloud SQL Auth Proxy.")}
						}
					}
					if v, ok := ip["require_ssl"].(bool); ok && !v && str(ip["ssl_mode"]) == "" {
						return []Finding{newFinding("SEC-GCP-SQL-SSL", Security, Medium, r, "Cloud SQL does not require TLS", "require_ssl is false.", "Set ssl_mode = \"ENCRYPTED_ONLY\".")}
					}
				}
			}
			return nil
		}},
		{ID: "SEC-GCP-IAM-PRIMITIVE", Types: []string{"google_project_iam_member", "google_project_iam_binding"}, Check: func(r Resource, _ Inventory) []Finding {
			role := r.s("role")
			if role == "roles/owner" || role == "roles/editor" {
				members := append(strs(r.Attrs["members"]), r.s("member"))
				for _, m := range members {
					if strings.HasPrefix(m, "serviceAccount:") || strings.HasPrefix(m, "allUsers") {
						return []Finding{newFinding("SEC-GCP-IAM-PRIMITIVE", Security, High, r, "Basic role granted to a workload", role+" is granted to "+m+".", "Grant predefined roles scoped to what the service needs.")}
					}
				}
			}
			return nil
		}},
	}
}

func hasEncryptionFor(inv Inventory, b Resource) bool {
	name := b.s("bucket")
	for _, r := range inv.Resources {
		if r.Type != "aws_s3_bucket_server_side_encryption_configuration" {
			continue
		}
		if name != "" && r.s("bucket") == name {
			return true
		}
		// unknown-at-plan references: match by Terraform name
		if strings.TrimPrefix(r.Address, "aws_s3_bucket_server_side_encryption_configuration.") == strings.TrimPrefix(b.Address, "aws_s3_bucket.") {
			return true
		}
	}
	return false
}

// adminPolicy reports whether an IAM policy JSON allows "*" on "*".
func adminPolicy(doc string) bool {
	if doc == "" {
		return false
	}
	var p struct {
		Statement any `json:"Statement"`
	}
	if err := jsonUnmarshal([]byte(doc), &p); err != nil {
		return false
	}
	for _, st := range list(p.Statement) {
		if !strings.EqualFold(str(st["Effect"]), "Allow") {
			continue
		}
		acts, ress := strs(st["Action"]), strs(st["Resource"])
		if contains(acts, "*") && contains(ress, "*") {
			return true
		}
	}
	return false
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// ScanSecurity runs rules over an inventory.
func ScanSecurity(inv Inventory, rules []SecurityRule) []Finding {
	byType := map[string][]SecurityRule{}
	for _, ru := range rules {
		for _, t := range ru.Types {
			byType[t] = append(byType[t], ru)
		}
	}
	out := []Finding{}
	seen := map[string]bool{}
	for _, r := range inv.Resources {
		for _, ru := range byType[r.Type] {
			for _, f := range ru.Check(r, inv) {
				if !seen[f.ID] {
					seen[f.ID] = true
					out = append(out, f)
				}
			}
		}
	}
	return out
}
