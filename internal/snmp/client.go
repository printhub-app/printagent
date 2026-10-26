package snmp

// Client exposes read operations only: there is deliberately no Set.
type Client interface {
	Get(oids ...string) ([]PDU, error)
	GetNext(oid string) (PDU, error)
	Walk(root string, fn func(PDU) error) error
	Close() error
}
