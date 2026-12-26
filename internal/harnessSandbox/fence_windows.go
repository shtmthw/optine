package harnessSandbox

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/shtmthw/optine/internal/harnessProxy"
)

// The fence is a set of persistent filters in the Windows Filtering Platform,
// the kernel part below Windows Firewall. They stop every connection of the
// sandbox account except to optine's proxy, whatever program makes it.
//
// The obvious filter, "block when the user is the sandbox account", has a
// hole: a program can make itself a token in which its own account counts only
// for denying, and then no longer matches. So the filters go the other way
// round. The first one lets everybody pass who is not denied as the sandbox
// account, and a token cannot shed what it is denied for. The last one blocks
// whoever is left, without asking who that is: a token can also switch off
// every group it has, and then matches no rule about users at all. Of the
// other programs on the computer, only one with such a token ends up there.
//
//	weight 15  allow   everybody except the sandbox account
//	       14  allow   TCP to 127.0.0.1, on the proxy's ports
//	       13  allow   loopback, for commands that keep the localhost group
//	        1  block   everything

// allUsers grants a filter's match to every token that is not stripped bare:
// everyone, the system's own accounts, services, virtual machines, restricted
// tokens and app containers.
const allUsers = "(A;;CC;;;WD)(A;;CC;;;SY)(A;;CC;;;BA)(A;;CC;;;LS)(A;;CC;;;NS)(A;;CC;;;AU)(A;;CC;;;BU)(A;;CC;;;IU)(A;;CC;;;SU)(A;;CC;;;RC)(A;;CC;;;S-1-5-80-0)(A;;CC;;;S-1-5-83-0)(A;;CC;;;AC)(A;;CC;;;S-1-15-2-2)"

var (
	layerConnect4 = windows.GUID{Data1: 0xc38d57d1, Data2: 0x05a7, Data3: 0x4c33, Data4: [8]byte{0x90, 0x4f, 0x7f, 0xbc, 0xee, 0xe6, 0x0e, 0x82}}
	layerConnect6 = windows.GUID{Data1: 0x4a72393b, Data2: 0x319f, Data3: 0x44bc, Data4: [8]byte{0x84, 0xc3, 0xba, 0x54, 0xdc, 0xb3, 0xb6, 0xb4}}
	layerAccept4  = windows.GUID{Data1: 0xe1cd9fe7, Data2: 0xf4b5, Data3: 0x4273, Data4: [8]byte{0x96, 0xc0, 0x59, 0x2e, 0x48, 0x7b, 0x86, 0x50}}
	layerAccept6  = windows.GUID{Data1: 0xa3b42c97, Data2: 0x9f04, Data3: 0x4672, Data4: [8]byte{0xb8, 0x7e, 0xce, 0xe9, 0xc4, 0x83, 0x25, 0x7f}}

	fieldUser          = windows.GUID{Data1: 0xaf043a0a, Data2: 0xb34d, Data3: 0x4f86, Data4: [8]byte{0x97, 0x9c, 0xc9, 0x03, 0x71, 0xaf, 0x6e, 0x66}}
	fieldRemoteAddress = windows.GUID{Data1: 0xb235ae9a, Data2: 0x1d64, Data3: 0x49b8, Data4: [8]byte{0xa4, 0x4c, 0x5f, 0xf3, 0xd9, 0x09, 0x50, 0x45}}
	fieldRemotePort    = windows.GUID{Data1: 0xc35a604d, Data2: 0xd22b, Data3: 0x4e1a, Data4: [8]byte{0x91, 0xb4, 0x68, 0xf6, 0x74, 0xee, 0x67, 0x4b}}
	fieldProtocol      = windows.GUID{Data1: 0x3971ef2b, Data2: 0x623e, Data3: 0x4f9a, Data4: [8]byte{0x8c, 0xb1, 0x6e, 0x79, 0xb8, 0x06, 0xb9, 0xa7}}
	fieldFlags         = windows.GUID{Data1: 0x632ce23b, Data2: 0x5167, Data3: 0x435c, Data4: [8]byte{0x86, 0xd7, 0xe9, 0x03, 0x68, 0x4a, 0xa8, 0x0c}}
)

const (
	typeUint8              = 1
	typeUint16             = 2
	typeUint32             = 3
	typeSecurityDescriptor = 14
	typeRange              = 0x102

	matchEqual       = 0
	matchRange       = 5
	matchFlagsAllSet = 6

	actionBlock = 0x1001
	actionAllow = 0x1002

	isLoopback = 1
	persistent = 1
)

// The structs below have the 64-bit layout of fwpmtypes.h; Check refuses
// 32-bit Windows.

type fwpValue struct {
	kind  uint32
	_     uint32
	value uintptr
}

type fwpBlob struct {
	size uint32
	data *byte
}

type fwpRange struct{ low, high fwpValue }

type fwpDisplay struct{ name, description *uint16 }

type fwpCondition struct {
	field windows.GUID
	match uint32
	_     uint32
	value fwpValue
}

type fwpFilter struct {
	key           windows.GUID
	display       fwpDisplay
	flags         uint32
	_             uint32
	provider      *windows.GUID
	providerData  fwpBlob
	layer         windows.GUID
	sublayer      windows.GUID
	weight        fwpValue
	numConditions uint32
	_             uint32
	conditions    *fwpCondition
	action        uint32
	actionFilter  windows.GUID
	_             uint32
	context       windows.GUID
	reserved      *windows.GUID
	id            uint64
	effective     fwpValue
}

type fwpSublayer struct {
	key          windows.GUID
	display      fwpDisplay
	flags        uint32
	_            uint32
	provider     *windows.GUID
	providerData fwpBlob
	weight       uint16
	_            [6]byte
}

var (
	fwpuclnt              = windows.NewLazySystemDLL("fwpuclnt.dll")
	procEngineOpen        = fwpuclnt.NewProc("FwpmEngineOpen0")
	procEngineClose       = fwpuclnt.NewProc("FwpmEngineClose0")
	procTransactionBegin  = fwpuclnt.NewProc("FwpmTransactionBegin0")
	procTransactionCommit = fwpuclnt.NewProc("FwpmTransactionCommit0")
	procTransactionAbort  = fwpuclnt.NewProc("FwpmTransactionAbort0")
	procSublayerAdd       = fwpuclnt.NewProc("FwpmSubLayerAdd0")
	procSublayerDeleteKey = fwpuclnt.NewProc("FwpmSubLayerDeleteByKey0")
	procFilterAdd         = fwpuclnt.NewProc("FwpmFilterAdd0")
	procFilterDeleteKey   = fwpuclnt.NewProc("FwpmFilterDeleteByKey0")
	errFilterNotFound     = syscall.Errno(0x80320003)
	errSublayerNotFound   = syscall.Errno(0x80320007)
)

// fenceRule is one filter in every layer of layers.
type fenceRule struct {
	name       string
	weight     uint8
	action     uint32
	user       string // SDDL of who it is for, "" for anyone
	layers     []windows.GUID
	conditions func(keep func(any)) []fwpCondition // besides the user
}

func fenceRules(sandbox, localhost *windows.SID) []fenceRule {
	both := []windows.GUID{layerConnect4, layerConnect6, layerAccept4, layerAccept6}

	return []fenceRule{
		{"everybody else", 15, actionAllow, fmt.Sprintf("(D;;CC;;;%s)", sandbox) + allUsers, both, nil},
		{"the proxy", 14, actionAllow, fmt.Sprintf("(A;;CC;;;%s)", sandbox), []windows.GUID{layerConnect4}, func(keep func(any)) []fwpCondition {
			ports := &fwpRange{fwpValue{kind: typeUint16, value: uintptr(harnessProxy.SecurePorts[0])}, fwpValue{kind: typeUint16, value: uintptr(harnessProxy.SecurePorts[1])}}
			keep(ports)
			const tcp = 6
			return []fwpCondition{
				{field: fieldProtocol, match: matchEqual, value: fwpValue{kind: typeUint8, value: tcp}},
				{field: fieldRemoteAddress, match: matchEqual, value: fwpValue{kind: typeUint32, value: 127<<24 | 1}},
				{field: fieldRemotePort, match: matchRange, value: fwpValue{kind: typeRange, value: uintptr(unsafe.Pointer(ports))}},
			}
		}},
		{"localhost", 13, actionAllow, fmt.Sprintf("(A;;CC;;;%s)", localhost), both, func(func(any)) []fwpCondition {
			return []fwpCondition{{field: fieldFlags, match: matchFlagsAllSet, value: fwpValue{kind: typeUint32, value: isLoopback}}}
		}},
		{"the sandbox", 1, actionBlock, "", both, nil},
	}
}

// fenceKey is a GUID for one part of an account's fence, the same every time,
// so a part can be found again to replace or remove it.
func fenceKey(sandbox *windows.SID, part string) windows.GUID {
	sum := sha256.Sum256([]byte("optine fence\x00" + sandbox.String() + "\x00" + part))
	key := windows.GUID{Data1: binary.LittleEndian.Uint32(sum[:]), Data2: binary.LittleEndian.Uint16(sum[4:]), Data3: binary.LittleEndian.Uint16(sum[6:])}
	copy(key.Data4[:], sum[8:16])

	return key
}

// installFence puts the filters for the account sandbox in place, replacing
// the ones of an earlier setup.
func installFence(sandbox, localhost *windows.SID) error {
	return inFirewall(func(engine uintptr) error {
		if err := dropFence(engine, sandbox); err != nil {
			return err
		}

		// A sublayer of its own: in one that accounts share, the first rule of
		// one account would let the other ones through.
		sublayer := fwpSublayer{
			key:     fenceKey(sandbox, "sublayer"),
			display: fwpDisplay{utf16Ptr("optine Secure Mode"), utf16Ptr("Keeps optine's sandbox account off the network")},
			flags:   persistent,
			weight:  0x8000,
		}
		if err := fwp(procSublayerAdd, engine, uintptr(unsafe.Pointer(&sublayer)), 0); err != nil {
			return fmt.Errorf("sublayer: %w", err)
		}

		for _, rule := range fenceRules(sandbox, localhost) {
			for i, layer := range rule.layers {
				if err := addRule(engine, sublayer.key, fenceKey(sandbox, fmt.Sprintf("%s %d", rule.name, i)), layer, rule); err != nil {
					return fmt.Errorf("%s: %w", rule.name, err)
				}
			}
		}

		return nil
	})
}

func addRule(engine uintptr, sublayer, key, layer windows.GUID, rule fenceRule) error {
	// Windows reads some of these through addresses in integers, which the
	// garbage collector does not see.
	var kept []any
	var conditions []fwpCondition
	if rule.user != "" {
		sd, err := windows.SecurityDescriptorFromString("O:SYG:SYD:" + rule.user)
		if err != nil {
			return err
		}
		users := &fwpBlob{size: sd.Length(), data: (*byte)(unsafe.Pointer(sd))}
		kept = append(kept, sd, users)
		conditions = append(conditions, fwpCondition{field: fieldUser, match: matchEqual, value: fwpValue{kind: typeSecurityDescriptor, value: uintptr(unsafe.Pointer(users))}})
	}
	if rule.conditions != nil {
		conditions = append(conditions, rule.conditions(func(v any) { kept = append(kept, v) })...)
	}

	filter := fwpFilter{
		key:           key,
		display:       fwpDisplay{utf16Ptr("optine Secure Mode: " + rule.name), nil},
		flags:         persistent,
		layer:         layer,
		sublayer:      sublayer,
		weight:        fwpValue{kind: typeUint8, value: uintptr(rule.weight)},
		numConditions: uint32(len(conditions)),
		conditions:    unsafe.SliceData(conditions),
		action:        rule.action,
	}
	var id uint64
	err := fwp(procFilterAdd, engine, uintptr(unsafe.Pointer(&filter)), 0, uintptr(unsafe.Pointer(&id)))
	runtime.KeepAlive(kept)

	return err
}

func removeFence(sandbox *windows.SID) error {
	return inFirewall(func(engine uintptr) error { return dropFence(engine, sandbox) })
}

func dropFence(engine uintptr, sandbox *windows.SID) error {
	for _, rule := range fenceRules(sandbox, sandbox) {
		for i := range rule.layers {
			key := fenceKey(sandbox, fmt.Sprintf("%s %d", rule.name, i))
			if err := fwp(procFilterDeleteKey, engine, uintptr(unsafe.Pointer(&key))); err != nil && !errors.Is(err, errFilterNotFound) {
				return err
			}
		}
	}
	key := fenceKey(sandbox, "sublayer")
	if err := fwp(procSublayerDeleteKey, engine, uintptr(unsafe.Pointer(&key))); err != nil && !errors.Is(err, errSublayerNotFound) {
		return err
	}

	return nil
}

// inFirewall runs change as one transaction: all of it applies, or nothing.
func inFirewall(change func(engine uintptr) error) error {
	const authnDefault = 0xffffffff
	var engine uintptr
	if err := fwp(procEngineOpen, 0, authnDefault, 0, 0, uintptr(unsafe.Pointer(&engine))); err != nil {
		return fmt.Errorf("opening the filtering platform: %w", err)
	}
	defer func() { _ = fwp(procEngineClose, engine) }()

	if err := fwp(procTransactionBegin, engine, 0); err != nil {
		return err
	}
	if err := change(engine); err != nil {
		_ = fwp(procTransactionAbort, engine)
		return err
	}

	return fwp(procTransactionCommit, engine)
}

func fwp(proc *windows.LazyProc, args ...uintptr) error {
	// The result is 32 bits wide, and an error code has the highest one set.
	if status, _, _ := proc.Call(args...); uint32(status) != 0 {
		return syscall.Errno(uint32(status))
	}

	return nil
}
