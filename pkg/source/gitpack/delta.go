package gitpack

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
)

// The instructions of a delta. A copy has the bit copyBit. Its low 4 bits name
// the bytes of the offset that follow, and the next 3 bits name the bytes of
// the size. Any other instruction above 0 inserts that number of bytes.
const (
	copyBit         = 0x80
	copyOffsetBytes = 4
	copySizeBytes   = 3
	byteBits        = 8
	// defaultCopy is the size of a copy whose size bytes are all zero.
	defaultCopy = 0x10000
)

// family is a base with the deltas that name it.
type family struct {
	base

	children []entry
}

// resolve makes the object of each delta, from the bases outward. It holds one
// base in memory at a time. A delta whose base is not in the pack, or that is
// part of a loop, stays without an object, and the pack is corrupt.
func (r *reader) resolve() error {
	var stack []family

	for i := range r.roots {
		stack = r.push(stack, &r.roots[i])

		for len(stack) > 0 {
			next := stack[len(stack)-1]

			made, err := r.applyAll(&next)
			if err != nil {
				return err
			}

			stack = stack[:len(stack)-1]
			for j := range made {
				stack = r.push(stack, &made[j])
			}
		}
	}

	if r.waiting != 0 {
		return fmt.Errorf("%w: %d deltas have no base in the pack", ErrCorrupt, r.waiting)
	}

	return nil
}

// push adds b to the stack when a delta waits for it. Each delta leaves the
// waiting lists here, so the work ends also when a delta
// makes its own base again.
func (r *reader) push(stack []family, b *base) []family {
	children := slices.Concat(r.byOffset[b.start], r.byID[b.key])
	if len(children) == 0 {
		return stack
	}

	delete(r.byOffset, b.start)
	delete(r.byID, b.key)

	return append(stack, family{base: *b, children: children})
}

// applyAll makes the object of each delta of f.
func (r *reader) applyAll(f *family) ([]base, error) {
	content, err := r.load(f)
	if err != nil {
		return nil, err
	}

	made := make([]base, 0, len(f.children))

	for _, child := range f.children {
		b, err := r.apply(content, f.typ, child)
		if err != nil {
			return nil, err
		}

		r.add(b.key, b.object)
		r.waiting--

		made = append(made, b)
	}

	return made, nil
}

// load returns the content of the base of f.
func (r *reader) load(f *family) ([]byte, error) {
	if f.size > r.limits.Delta {
		return nil, fmt.Errorf("%w: the base of a delta has more than %d bytes", ErrTooLarge, r.limits.Delta)
	}

	if f.spooled {
		b := make([]byte, f.size)
		if _, err := io.ReadFull(io.NewSectionReader(r.stored, f.offset, f.size), b); err != nil {
			return nil, fmt.Errorf("read the spool: %w", err)
		}

		return b, nil
	}

	// A bytes.Buffer grows when it has less than bytes.MinRead free bytes
	// before the last read. Without this space it would hold the object 3 times.
	b := bytes.NewBuffer(make([]byte, 0, f.size+bytes.MinRead))
	if err := r.inflater.copy(b, r.at(f.offset), f.size, f.start); err != nil {
		return nil, err
	}

	return b.Bytes(), nil
}

// at returns the bytes of the pack from offset to the trailer. They are valid
// until the next call.
func (r *reader) at(offset int64) *bufio.Reader {
	r.packed.Reset(io.NewSectionReader(r.pack, offset, r.end-offset))

	return r.packed
}

// apply makes one object from its base and writes it to the spool.
func (r *reader) apply(content []byte, typ Type, child entry) (base, error) {
	z, err := r.inflater.open(r.at(child.delta.offset))
	if err != nil {
		return base{}, err
	}

	// Defense in depth: entries checked that the instructions have exactly
	// this size. The limit stays so that a pack that changes after that check
	// cannot give more.
	r.delta.Reset(io.LimitReader(z, child.delta.size))

	size, err := r.sizes(r.delta, int64(len(content)), child.start)
	if err != nil {
		return base{}, err
	}

	sum := newObjectHash(r.format, typ, size)
	r.made.Reset(r.spool)
	out := &result{to: io.MultiWriter(sum, r.made), left: size, start: child.start}

	if runErr := out.run(r.delta, content); runErr != nil {
		return base{}, runErr
	}

	if err = r.made.Flush(); err != nil {
		return base{}, fmt.Errorf("write the spool: %w", err)
	}

	o := object{offset: r.spooled, size: size, spooled: true, typ: typ}
	r.spooled += size

	return base{object: o, start: child.start, key: sumID(sum)}, nil
}

// sizes reads the two sizes at the start of a delta, checks that of the base,
// and returns that of the result.
func (r *reader) sizes(in io.ByteReader, have, start int64) (int64, error) {
	want, err := number(in, 0)
	if err != nil || want != have {
		return 0, corrupt(start, "a delta for a base of another size")
	}

	size, err := number(in, 0)
	if err != nil {
		return 0, corrupt(start, "a delta with no result size")
	}

	if size > r.limits.Delta {
		return 0, fmt.Errorf("%w: a delta makes an object of more than %d bytes", ErrTooLarge, r.limits.Delta)
	}

	return size, r.grow(size)
}

// result receives the object that a delta makes.
type result struct {
	to    io.Writer
	left  int64
	start int64
}

// run does each instruction of in.
func (o *result) run(in *bufio.Reader, content []byte) error {
	for {
		op, err := in.ReadByte()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return corrupt(o.start, "a broken delta")
		}

		switch {
		case op&copyBit != 0:
			err = o.copy(in, op, content)
		case op != 0:
			err = o.insert(in, int64(op))
		default:
			err = corrupt(o.start, "an unknown delta instruction")
		}

		if err != nil {
			return err
		}
	}

	if o.left != 0 {
		return corrupt(o.start, "a delta that makes less than its result size")
	}

	return nil
}

// take counts n bytes of the result before they are written.
func (o *result) take(n int64) error {
	if n > o.left {
		return corrupt(o.start, "a delta that makes more than its result size")
	}

	o.left -= n

	return nil
}

// insert writes the next n bytes of the instructions.
func (o *result) insert(in *bufio.Reader, n int64) error {
	if err := o.take(n); err != nil {
		return err
	}

	b := make([]byte, n)
	if _, err := io.ReadFull(in, b); err != nil {
		return corrupt(o.start, "an insert that ends too early")
	}

	return o.write(b)
}

// copy writes a part of the base.
func (o *result) copy(in *bufio.Reader, op byte, content []byte) error {
	offset, err := o.operand(in, op, copyOffsetBytes)
	if err != nil {
		return err
	}

	n, err := o.operand(in, op>>copyOffsetBytes, copySizeBytes)
	if err != nil {
		return err
	}

	if n == 0 {
		n = defaultCopy
	}

	// The offset has at most 32 bits and the size 24 bits, so the sum does not
	// overflow.
	if offset+n > int64(len(content)) {
		return corrupt(o.start, "a copy outside its base")
	}

	if err := o.take(n); err != nil {
		return err
	}

	return o.write(content[offset : offset+n])
}

// operand reads a number of a copy. Bit i of flags says that byte i follows.
func (o *result) operand(in *bufio.Reader, flags byte, size int) (int64, error) {
	var n int64

	for i := range size {
		if flags>>i&1 == 0 {
			continue
		}

		b, err := in.ReadByte()
		if err != nil {
			return 0, corrupt(o.start, "a copy that ends too early")
		}

		n |= int64(b) << (i * byteBits)
	}

	return n, nil
}

func (o *result) write(b []byte) error {
	if _, err := o.to.Write(b); err != nil {
		return fmt.Errorf("write the spool: %w", err)
	}

	return nil
}
