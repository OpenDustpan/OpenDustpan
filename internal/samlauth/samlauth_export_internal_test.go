package samlauth

import "github.com/beevik/etree"

// The two layers of ParseXML, so that the external tests send hostile input
// to each layer without the other layer in front of it.

// GuardStage runs the token guard of ParseXML alone on data.
func GuardStage(data []byte) error { return guard(data) }

// TreeStage runs the etree layer of ParseXML alone on data.
func TreeStage(data []byte) (*etree.Document, error) { return readTree(data) }
