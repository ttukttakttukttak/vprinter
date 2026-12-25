package snmpserver

import (
	"bytes"
	"testing"
)

func TestBuildPrinterSNMPResponse(t *testing.T) {
	// Construct SNMPv1 GetRequest for hrDeviceStatus.1 (1.3.6.1.2.1.25.3.2.1.5.1) & hrPrinterStatus.1
	makeVB := func(oid []byte) []byte {
		var b bytes.Buffer
		b.Write(encodeBER(0x06, oid))
		b.Write([]byte{0x05, 0x00}) // NULL
		return encodeBER(0x30, b.Bytes())
	}

	var vbList bytes.Buffer
	vbList.Write(makeVB(oidHrDeviceStatus))
	vbList.Write(makeVB(oidHrPrinterStatus))

	var pdu bytes.Buffer
	pdu.Write(encodeBER(0x02, []byte{0x01, 0x23})) // request-id
	pdu.Write(encodeBER(0x02, []byte{0x00}))       // error-status
	pdu.Write(encodeBER(0x02, []byte{0x00}))       // error-index
	pdu.Write(encodeBER(0x30, vbList.Bytes()))

	var msg bytes.Buffer
	msg.Write(encodeBER(0x02, []byte{0x00})) // version: SNMPv1
	msg.Write(encodeBER(0x04, []byte("public")))
	msg.Write(encodeBER(0xA0, pdu.Bytes())) // GetRequest

	req := encodeBER(0x30, msg.Bytes())
	resp := BuildPrinterSNMPResponse(req)
	if len(resp) == 0 {
		t.Fatal("expected non-empty SNMP GetResponse")
	}
	if !bytes.Contains(resp, []byte{0xA2}) {
		t.Fatal("expected GetResponse PDU tag 0xA2")
	}
	// Verify running(2) and idle(3) integer encodings exist in response
	if !bytes.Contains(resp, []byte{0x02, 0x01, 0x02}) || !bytes.Contains(resp, []byte{0x02, 0x01, 0x03}) {
		t.Fatalf("expected running(2) and idle(3) values in SNMP response: %x", resp)
	}
}
