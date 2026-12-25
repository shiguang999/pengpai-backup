"""Offline synthetic identity and trust-anchor fixture for Windows protocol tests.

This creates a throw-away account id and self-signed local certificate chain
(root -> intermediate -> NAS leaf) with the same ECDSA P-256 / subject layout
as the original Xiaomi enrollment contract.  It is only for local testing of
certificate parsing, chain verification and listener startup; it is not a real
Xiaomi account and is never trusted by any real service.
"""
from __future__ import annotations

import base64
import datetime
import hashlib
import json
from pathlib import Path
import secrets
import uuid
import warnings

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.x509.oid import NameOID


def _name(common_name):
    # Lyra CNs intentionally exceed X.520's 64-character limit.
    with warnings.catch_warnings():
        warnings.filterwarnings("ignore", message="Attribute's length must be.*", category=UserWarning)
        try:
            attribute = x509.NameAttribute(NameOID.COMMON_NAME, common_name, _validate=False)
        except TypeError:
            attribute = x509.NameAttribute(NameOID.COMMON_NAME, common_name)
    return x509.Name([attribute])


def _certificate(subject, issuer, public_key, issuer_key, *, ca, path_length=None, key_cert_sign=False):
    builder = (x509.CertificateBuilder()
               .subject_name(subject)
               .issuer_name(issuer)
               .public_key(public_key)
               .serial_number(x509.random_serial_number())
               .not_valid_before(datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=1))
               .not_valid_after(datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(days=365))
               .add_extension(x509.BasicConstraints(ca=ca, path_length=path_length), critical=True))
    if ca:
        builder = builder.add_extension(
            x509.KeyUsage(digital_signature=True, content_commitment=False, key_encipherment=False,
                          data_encipherment=False, key_agreement=False, key_cert_sign=key_cert_sign,
                          crl_sign=False, encipher_only=False, decipher_only=False), critical=True)
    else:
        builder = builder.add_extension(
            x509.KeyUsage(digital_signature=True, content_commitment=False, key_encipherment=False,
                          data_encipherment=False, key_agreement=False, key_cert_sign=False,
                          crl_sign=False, encipher_only=False, decipher_only=False), critical=True)
    return builder.sign(issuer_key, hashes.SHA256())


def make_synthetic_identity(root, account="1234567890"):
    """Create ``root/identity`` and ``root/public-root.json``; return metadata."""
    root = Path(root)
    identity = root / "identity"
    identity.mkdir(parents=True, exist_ok=True)
    account = str(account)
    digest = hashlib.sha256(secrets.token_bytes(32)).digest()
    did = base64.urlsafe_b64encode(digest).decode().rstrip("=")
    account_hash = base64.urlsafe_b64encode(
        hashlib.sha256((did + account).encode()).digest()).decode().rstrip("=")

    root_key = ec.generate_private_key(ec.SECP256R1())
    intermediate_key = ec.generate_private_key(ec.SECP256R1())
    device_key = ec.generate_private_key(ec.SECP256R1())
    root_name = _name("Pengpai Test Root")
    intermediate_name = _name("Pengpai Test Intermediate")
    root_cert = _certificate(root_name, root_name, root_key.public_key(), root_key,
                             ca=True, key_cert_sign=True)
    intermediate_cert = _certificate(intermediate_name, root_name, intermediate_key.public_key(), root_key,
                                     ca=True, key_cert_sign=True)
    leaf_cert = _certificate(_name(f"lyra.{account_hash}.{did}.20"), intermediate_name,
                             device_key.public_key(), intermediate_key, ca=False)

    def pem(cert):
        return cert.public_bytes(serialization.Encoding.PEM)

    (identity / "device-hash.bin").write_bytes(digest)
    (identity / "signing-key.pem").write_bytes(device_key.private_bytes(
        serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()))
    (identity / "account-uid.json").write_text(json.dumps({"account_uid": account}), encoding="utf-8")
    (identity / "uni-did.txt").write_text(str(uuid.uuid4()), encoding="utf-8")
    (identity / "discovery-version.json").write_text(json.dumps({"state_version": 1}), encoding="utf-8")
    (identity / "mijia-cert2.pem").write_bytes(pem(intermediate_cert))
    (identity / "mijia-cert3.pem").write_bytes(pem(leaf_cert))

    anchor = {
        "publicKey": base64.b64encode(root_cert.public_key().public_bytes(
            serialization.Encoding.DER, serialization.PublicFormat.SubjectPublicKeyInfo)).decode(),
        "subject": base64.b64encode(root_cert.subject.public_bytes()).decode(),
        "notBefore": int(root_cert.not_valid_before_utc.timestamp()),
        "notAfter": int(root_cert.not_valid_after_utc.timestamp()),
        "maxPathLen": -1,
    }
    (root / "public-root.json").write_text(json.dumps(anchor), encoding="utf-8")
    return {"root": str(root), "identity": str(identity), "did": did, "account": account,
            "anchor": anchor, "anchor_text": json.dumps(anchor), "device_key": device_key,
            "leaf_cert": leaf_cert, "intermediate_cert": intermediate_cert, "root_cert": root_cert}


if __name__ == "__main__":
    import argparse
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path)
    arguments = parser.parse_args()
    details = make_synthetic_identity(arguments.root)
    print(json.dumps({"root": details["root"], "did_prefix": details["did"][:8],
                      "anchor_file": str(Path(details["root"]) / "public-root.json")}))
