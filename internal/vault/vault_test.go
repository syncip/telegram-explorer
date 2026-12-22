package vault

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestPassphraseAndPurpose(t *testing.T) {
	v, header, err := Create("richtig")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Unlock(header, "falsch"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	again, err := Unlock(header, "richtig")
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := v.Seal("a", []byte("geheim"))
	if got, err := again.Open("a", sealed); err != nil || string(got) != "geheim" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := again.Open("b", sealed); err == nil {
		t.Fatal("a value opened for another purpose")
	}
}

func TestSegmentsAreBound(t *testing.T) {
	v, _, _ := Create("pw")
	key, _ := v.NewFileKey()
	fc, _ := v.FileCipher(key, 100)
	sealed := fc.SealSegment(nil, 3, []byte("inhalt"))
	if got, err := fc.OpenSegment(3, sealed); err != nil || string(got) != "inhalt" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := fc.OpenSegment(4, sealed); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("moved segment: %v", err)
	}
	other, _ := v.FileCipher(key, 99)
	if _, err := other.OpenSegment(3, sealed); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("other size: %v", err)
	}
	sealed[0] ^= 1
	if _, err := fc.OpenSegment(3, sealed); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("changed segment: %v", err)
	}
}

func TestStreamBackupCutOff(t *testing.T) {
	v, header, _ := Create("pw")
	var buf bytes.Buffer
	w, err := v.NewStreamBackup(&buf, header)
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("x"), streamChunk+10)
	w.Write(data)
	w.Close()
	r, err := OpenStreamBackup(bytes.NewReader(buf.Bytes()), "pw")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
	r, _ = OpenStreamBackup(bytes.NewReader(buf.Bytes()[:buf.Len()-1]), "pw")
	if _, err := io.ReadAll(r); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("cut off: %v", err)
	}
}
