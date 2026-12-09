"""Independently re-derive the Go golden vectors with Python's json and the
`cryptography` Ed25519 implementation. Usage: python3 -I crosscheck_vectors.py <golden.json>"""
import base64, hashlib, json, sys
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey

def jcs(v):  # valid for the integer/string-only subset the schema allows
    return json.dumps(v, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()

g = json.load(open(sys.argv[1], encoding="utf-8"))
canon = g["manifestCanonical"].encode()
assert jcs(json.loads(canon)) == canon, "manifest is not canonical"
assert g["bundleDigest"] == "sha256:" + hashlib.sha256(canon).hexdigest(), "bundle digest mismatch"
pub = bytes.fromhex(g["policyPublicKeyHex"])
assert g["policyKeyId"] == "sha256:" + hashlib.sha256(pub).hexdigest(), "key id mismatch"
env = g["policyAttestation"]
payload = base64.b64decode(env["payload"], validate=True)
t = env["payloadType"].encode()
pae = b"DSSEv1 %d %s %d %s" % (len(t), t, len(payload), payload)
Ed25519PublicKey.from_public_bytes(pub).verify(base64.b64decode(env["signatures"][0]["sig"]), pae)
st = json.loads(payload)
assert jcs(st) == payload, "statement payload is not canonical"
assert st["_type"] == "https://in-toto.io/Statement/v1"
assert st["subject"][0]["digest"]["sha256"] == g["bundleDigest"].split(":", 1)[1]
print("OK: digest, key id, DSSE signature and in-toto subject all match")
