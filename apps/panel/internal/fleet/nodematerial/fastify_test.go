package nodematerial

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Enable with PANEL_NODE_MATERIAL_TEST_FASTIFY=1 in an installed workspace.
// Only ephemeral fixture keys pass between the processes on stdin/stdout.
func TestFastifyIssuanceRoundTrip(t *testing.T) {
	if os.Getenv("PANEL_NODE_MATERIAL_TEST_FASTIFY") != "1" {
		t.Skip("requires the installed Fastify test workspace")
	}
	backend := os.Getenv("ICESLAB_BACKEND")
	if !filepath.IsAbs(backend) {
		t.Fatal("ICESLAB_BACKEND must point to an absolute archived backend path")
	}
	if info, err := os.Stat(filepath.Join(backend, "package.json")); err != nil || !info.Mode().IsRegular() {
		t.Fatal("archived backend package.json is missing or invalid")
	}
	run := func(source string, input []byte) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "node", "--import", "tsx", "--input-type=module", "--eval", source)
		cmd.Dir = backend
		cmd.Stdin = bytes.NewReader(input)
		out, e := cmd.Output()
		if e != nil {
			t.Fatal("Fastify synthetic certificate helper failed")
		}
		return out
	}
	type pair struct {
		CertPEM       string `json:"certPem"`
		PrivateKeyPEM string `json:"privateKeyPem"`
	}
	var generated struct{ CA, Client pair }
	if e := json.Unmarshal(run(`import {generateCa,generatePanelClientCert} from './src/modules/keygen/keygen.crypto.ts';
 const CA=await generateCa(),Client=await generatePanelClientCert(CA);
 process.stdout.write(JSON.stringify({CA,Client}));`, nil), &generated); e != nil {
		t.Fatal("read synthetic Fastify identity")
	}
	now := time.Now()
	root, e := loadIdentity(generated.CA.CertPEM, generated.CA.PrivateKeyPEM)
	if e != nil || !caUsable(root, now) {
		t.Fatal("cannot reuse Fastify CA")
	}
	client, e := loadIdentity(generated.Client.CertPEM, generated.Client.PrivateKeyPEM)
	if e != nil || !clientUsable(root, client, now) {
		t.Fatal("cannot use Fastify panel-client identity")
	}
	in := demoInput()
	out, e := build(in, root, client, now)
	if e != nil {
		t.Fatal(e)
	}
	verifyInput, e := json.Marshal(map[string]any{"blob": out, "clientCert": client.pem, "secret": base64.RawURLEncoding.EncodeToString(in.HeartbeatSecret)})
	if e != nil {
		t.Fatal("encode fixture")
	}
	ok := run(`import fs from 'node:fs';import {X509Certificate} from 'node:crypto';import {certFingerprintSha256} from './src/modules/keygen/keygen.crypto.ts';
 import {verifyHeartbeatToken} from './src/modules/nodes/heartbeat-token.ts';
 const {blob,clientCert,secret}=JSON.parse(fs.readFileSync(0,'utf8')), p=JSON.parse(Buffer.from(blob,'base64url'));
 const signer=new X509Certificate(p.caCertPem),leaf=new X509Certificate(p.nodeCertPem);
 const heartbeat=await verifyHeartbeatToken(p.heartbeatToken,async()=>Buffer.from(secret,'base64url'));
 process.stdout.write(String(heartbeat?.nodeId===p.nodeId && p.panelClientFingerprint===await certFingerprintSha256(clientCert) && leaf.verify(signer.publicKey) && leaf.checkIP('127.0.0.1')==='127.0.0.1'));`, verifyInput)
	if string(ok) != "true" {
		t.Fatal("Fastify rejected heartbeat, pin, SAN or signature in Go-issued payload")
	}
	goRoot, e := generateAuthority(now)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := json.Marshal(pair{goRoot.pem, goRoot.keyPEM})
	if e != nil {
		t.Fatal("encode fixture authority")
	}
	var fromTS pair
	if e = json.Unmarshal(run(`import fs from 'node:fs';import {generateNodeCert} from './src/modules/keygen/keygen.crypto.ts';
 const ca=JSON.parse(fs.readFileSync(0,'utf8'));
 process.stdout.write(JSON.stringify(await generateNodeCert(ca,{commonName:'legacy.test',sans:[{type:'dns',value:'legacy.test'}]})));`, raw), &fromTS); e != nil {
		t.Fatal("Fastify could not sign under Go-issued CA")
	}
	leaf, e := loadIdentity(fromTS.CertPEM, fromTS.PrivateKeyPEM)
	if e != nil || leaf.cert.CheckSignatureFrom(goRoot.cert) != nil || leaf.cert.VerifyHostname("legacy.test") != nil {
		t.Fatal("invalid Fastify leaf under Go CA")
	}
}
