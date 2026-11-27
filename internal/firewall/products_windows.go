//go:build windows

package firewall

import (
	"fmt"
	"runtime"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
)

// Products lists the third-party firewalls registered with Windows Security
// Center (ESET, Norton, Bitdefender and the like). Windows Server has no
// Security Center, so an error there just means none are known.
func Products() ([]Product, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// S_FALSE (1): COM is already set up on this thread in the same mode; it
	// still counts as an init, so it is still paired with CoUninitialize.
	// RPC_E_CHANGED_MODE: the thread is already in another apartment. COM is
	// usable, but this call did not init it, so it must not uninit it.
	const rpcEChangedMode = 0x80010106
	uninit := true
	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		oe, ok := err.(*ole.OleError)
		switch {
		case ok && oe.Code() == 1:
		case ok && uint32(oe.Code()) == rpcEChangedMode:
			uninit = false
		default:
			return nil, fmt.Errorf("COM: %w", err)
		}
	}
	if uninit {
		defer ole.CoUninitialize()
	}

	unknown, err := oleutil.CreateObject("WbemScripting.SWbemLocator")
	if err != nil {
		return nil, fmt.Errorf("WMI locator: %w", err)
	}
	defer unknown.Release()
	locator, err := unknown.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return nil, fmt.Errorf("WMI locator: %w", err)
	}
	defer locator.Release()

	conn, err := oleutil.CallMethod(locator, "ConnectServer", nil, `root\SecurityCenter2`)
	if err != nil {
		return nil, fmt.Errorf("Security Center: %w", err)
	}
	svc := conn.ToIDispatch()
	defer svc.Release()

	res, err := oleutil.CallMethod(svc, "ExecQuery", "SELECT displayName, productState FROM FirewallProduct")
	if err != nil {
		return nil, fmt.Errorf("Security Center query: %w", err)
	}
	list := res.ToIDispatch()
	defer list.Release()

	countVar, err := oleutil.GetProperty(list, "Count")
	if err != nil {
		return nil, fmt.Errorf("Security Center query: %w", err)
	}
	count := int(countVar.Val)

	var out []Product
	for i := 0; i < count; i++ {
		itemVar, err := oleutil.CallMethod(list, "ItemIndex", i)
		if err != nil {
			return nil, fmt.Errorf("Security Center item %d: %w", i, err)
		}
		item := itemVar.ToIDispatch()
		name, _ := oleutil.GetProperty(item, "displayName")
		state, _ := oleutil.GetProperty(item, "productState")
		p := Product{}
		// Value copies the BSTR into Go memory; Clear frees the COM copy.
		if name != nil {
			p.Name, _ = name.Value().(string)
			name.Clear()
		}
		if state != nil {
			p.Enabled = productEnabled(uint32(state.Val))
			state.Clear()
		}
		item.Release()
		if p.Name != "" {
			out = append(out, p)
		}
	}
	return out, nil
}
