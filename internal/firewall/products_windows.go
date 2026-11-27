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
	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		// S_FALSE: COM was already set up on this thread, which is fine.
		if oe, ok := err.(*ole.OleError); !ok || oe.Code() != 1 {
			return nil, fmt.Errorf("COM: %w", err)
		}
	}
	defer ole.CoUninitialize()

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
		if name != nil {
			p.Name, _ = name.Value().(string)
		}
		if state != nil {
			p.Enabled = productEnabled(uint32(state.Val))
		}
		item.Release()
		if p.Name != "" {
			out = append(out, p)
		}
	}
	return out, nil
}
