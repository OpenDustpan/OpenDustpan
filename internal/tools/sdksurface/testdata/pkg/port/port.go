package port

import (
	"opendustpan.org/opendustpan/internal/hidden"
	"opendustpan.org/opendustpan/pkg/port/internal/detail"
)

type Store interface {
	Read() *Record
	Write([]hidden.Value)
}
type Box[T any] struct{ Item T }
type Record struct {
	Next *Record
	hidden.Value
	Arg     Box[hidden.Value]
	private hidden.Value
}

func (*Record) Method() detail.Nested { return 0 }

type Alias = hidden.Value
type Unused string
type Failure struct{}

func (*Failure) Error() string                        { return "" }
func Generic[T interface{ ~string | hidden.Alias }]() {}

var Lookup map[hidden.Value]chan *hidden.Value

const Version = 2
