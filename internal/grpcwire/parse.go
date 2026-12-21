package grpcwire

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/bufbuild/protocompile"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Source formats of a grpc contract (contract.source.format).
const (
	FormatProto    = "proto"    // a .proto entry file; imports resolve below source.root
	FormatProtoset = "protoset" // a binary FileDescriptorSet (protoc --include_imports --descriptor_set_out)
)

// ImporterID names the built-in importer; approval digests bind to it (RL-FR-05).
const ImporterID = "rolloutlab-grpc-importer@1"

// MaxFiles bounds the files one contract may load (entry, imports and descriptor-set files).
const MaxFiles = 64

// Reader returns a file of the release tree by its slash-separated path.
type Reader func(path string) ([]byte, error)

// ParseProto compiles the .proto file entry (relative to the release tree) and its imports with a
// pure-Go compiler. Imports are names below root ("" is the release root); google/protobuf
// well-known types are built in. It returns the model and the release paths it read, sorted.
func ParseProto(ctx context.Context, root, entry string, read Reader) (*Contract, []string, error) {
	root = strings.Trim(root, "/")
	name := entry
	if root != "" {
		if !strings.HasPrefix(entry, root+"/") {
			return nil, nil, fmt.Errorf("source.file %s is not below source.root %s", entry, root)
		}
		name = strings.TrimPrefix(entry, root+"/")
	}
	var used []string
	count := 0
	acc := func(imp string) (io.ReadCloser, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if strings.HasPrefix(imp, "/") || strings.Contains(imp, "\\") || path.Clean(imp) != imp || strings.HasPrefix(imp, "../") || imp == ".." {
			return nil, fmt.Errorf("import %q is not a clean relative path", imp)
		}
		if strings.HasPrefix(imp, "google/protobuf/") {
			return nil, os.ErrNotExist // well-known types are built in and cannot be replaced
		}
		p := imp
		if root != "" {
			p = root + "/" + imp
		}
		data, err := read(p)
		if err != nil {
			return nil, err
		}
		count++
		if count > MaxFiles {
			return nil, fmt.Errorf("more than %d proto files", MaxFiles)
		}
		used = append(used, p)
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	c := protocompile.Compiler{
		Resolver:       protocompile.WithStandardImports(&protocompile.SourceResolver{Accessor: acc}),
		MaxParallelism: 1,
		SourceInfoMode: protocompile.SourceInfoNone,
	}
	files, err := c.Compile(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	var fds []protoreflect.FileDescriptor
	for _, f := range files {
		fds = append(fds, f)
	}
	model, err := fromFiles(fds)
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(used)
	return model, used, nil
}

// ParseDescriptorSet reads a binary FileDescriptorSet that contains every imported file.
func ParseDescriptorSet(data []byte) (*Contract, error) {
	var set descriptorpb.FileDescriptorSet
	if err := (proto.UnmarshalOptions{RecursionLimit: 64}).Unmarshal(data, &set); err != nil {
		return nil, fmt.Errorf("not a FileDescriptorSet: %v", err)
	}
	if len(set.File) == 0 {
		return nil, fmt.Errorf("FileDescriptorSet has no files")
	}
	if len(set.File) > MaxFiles {
		return nil, fmt.Errorf("more than %d files in the FileDescriptorSet", MaxFiles)
	}
	reg, err := protodesc.NewFiles(&set)
	if err != nil {
		return nil, fmt.Errorf("FileDescriptorSet: %v", err)
	}
	var fds []protoreflect.FileDescriptor
	reg.RangeFiles(func(f protoreflect.FileDescriptor) bool { fds = append(fds, f); return true })
	return fromFiles(fds)
}

// fromFiles normalises the given files and all files they import.
func fromFiles(roots []protoreflect.FileDescriptor) (*Contract, error) {
	all := map[string]protoreflect.FileDescriptor{}
	var visit func(f protoreflect.FileDescriptor)
	visit = func(f protoreflect.FileDescriptor) {
		if _, ok := all[f.Path()]; ok {
			return
		}
		all[f.Path()] = f
		imps := f.Imports()
		for i := 0; i < imps.Len(); i++ {
			visit(imps.Get(i).FileDescriptor)
		}
	}
	for _, f := range roots {
		visit(f)
	}
	if len(all) > MaxFiles+32 {
		return nil, fmt.Errorf("more than %d files", MaxFiles)
	}
	paths := make([]string, 0, len(all))
	for p := range all {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	c := &Contract{files: new(protoregistry.Files)}
	for _, p := range paths {
		f := all[p]
		if f.IsPlaceholder() {
			return nil, fmt.Errorf("import %s is not resolved", p)
		}
		c.Files = append(c.Files, p)
		if err := c.files.RegisterFile(f); err != nil {
			return nil, err
		}
		svcs := f.Services()
		for i := 0; i < svcs.Len(); i++ {
			sd := svcs.Get(i)
			s := Service{Name: string(sd.FullName())}
			ms := sd.Methods()
			for j := 0; j < ms.Len(); j++ {
				md := ms.Get(j)
				s.Methods = append(s.Methods, Method{Name: string(md.Name()), Input: string(md.Input().FullName()),
					Output: string(md.Output().FullName()), ClientStreaming: md.IsStreamingClient(), ServerStreaming: md.IsStreamingServer()})
			}
			c.Services = append(c.Services, s)
		}
		addMessages(c, f.Messages())
		addEnums(c, f.Enums())
	}
	sort.Slice(c.Services, func(i, j int) bool { return c.Services[i].Name < c.Services[j].Name })
	sort.Slice(c.Messages, func(i, j int) bool { return c.Messages[i].Name < c.Messages[j].Name })
	sort.Slice(c.Enums, func(i, j int) bool { return c.Enums[i].Name < c.Enums[j].Name })
	return c, nil
}

func addMessages(c *Contract, ms protoreflect.MessageDescriptors) {
	for i := 0; i < ms.Len(); i++ {
		md := ms.Get(i)
		m := Message{Name: string(md.FullName())}
		fs := md.Fields()
		for j := 0; j < fs.Len(); j++ {
			fd := fs.Get(j)
			f := Field{Name: string(fd.Name()), Number: int32(fd.Number()), Type: fd.Kind().String(), Label: fd.Cardinality().String()}
			switch fd.Kind() {
			case protoreflect.MessageKind, protoreflect.GroupKind:
				f.TypeName = string(fd.Message().FullName())
			case protoreflect.EnumKind:
				f.TypeName = string(fd.Enum().FullName())
			}
			if o := fd.ContainingOneof(); o != nil && !o.IsSynthetic() {
				f.Oneof = string(o.Name())
			}
			m.Fields = append(m.Fields, f)
		}
		sort.Slice(m.Fields, func(a, b int) bool { return m.Fields[a].Number < m.Fields[b].Number })
		rr := md.ReservedRanges()
		for j := 0; j < rr.Len(); j++ {
			r := rr.Get(j) // [start, end)
			m.Reserved = append(m.Reserved, Range{Start: int32(r[0]), End: int32(r[1]) - 1})
		}
		rn := md.ReservedNames()
		for j := 0; j < rn.Len(); j++ {
			m.ReservedNames = append(m.ReservedNames, string(rn.Get(j)))
		}
		c.Messages = append(c.Messages, m)
		addMessages(c, md.Messages())
		addEnums(c, md.Enums())
	}
}

func addEnums(c *Contract, es protoreflect.EnumDescriptors) {
	for i := 0; i < es.Len(); i++ {
		ed := es.Get(i)
		e := Enum{Name: string(ed.FullName()), Closed: ed.IsClosed()}
		vs := ed.Values()
		for j := 0; j < vs.Len(); j++ {
			e.Values = append(e.Values, EnumValue{Name: string(vs.Get(j).Name()), Number: int32(vs.Get(j).Number())})
		}
		rr := ed.ReservedRanges()
		for j := 0; j < rr.Len(); j++ {
			r := rr.Get(j) // inclusive
			e.Reserved = append(e.Reserved, Range{Start: int32(r[0]), End: int32(r[1])})
		}
		rn := ed.ReservedNames()
		for j := 0; j < rn.Len(); j++ {
			e.ReservedNames = append(e.ReservedNames, string(rn.Get(j)))
		}
		c.Enums = append(c.Enums, e)
	}
}
