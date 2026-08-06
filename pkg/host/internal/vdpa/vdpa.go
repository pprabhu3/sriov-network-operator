package vdpa

import (
	"errors"
	"fmt"
	"syscall"

	"github.com/vishvananda/netlink"
	"sigs.k8s.io/controller-runtime/pkg/log"

	constants "github.com/k8snetworkplumbingwg/sriov-network-operator/pkg/consts"
	netlinkLibPkg "github.com/k8snetworkplumbingwg/sriov-network-operator/pkg/host/internal/lib/netlink"
	"github.com/k8snetworkplumbingwg/sriov-network-operator/pkg/host/types"
)

const (
	VhostVdpaDriver  = "vhost_vdpa"
	VirtioVdpaDriver = "virtio_vdpa"
)

type vdpa struct {
	kernel     types.KernelInterface
	netlinkLib netlinkLibPkg.NetlinkLib
}

func New(k types.KernelInterface, netlinkLib netlinkLibPkg.NetlinkLib) types.VdpaInterface {
	return &vdpa{kernel: k, netlinkLib: netlinkLib}
}

// CreateVDPADevice creates VDPA device for VF with required type,
// pciAddr - PCI address of the VF
// vdpaType - type of the VDPA device to create: virtio or vhost
// maxVirtQueuePairs - maximum number of virtqueue pairs; defaults to 32 if 0
// virtioFeatures - optional list of virtio feature names to enable (e.g. "VIRTIO_NET_F_CSUM")
func (v *vdpa) CreateVDPADevice(pciAddr, vdpaType string, maxVirtQueuePairs int, virtioFeatures []string) error {
	if maxVirtQueuePairs == 0 {
		maxVirtQueuePairs = 32
	}
	expectedVDPAName := generateVDPADevName(pciAddr)
	funcLog := log.Log.WithValues("device", pciAddr, "vdpaType", vdpaType, "name", expectedVDPAName,
		"maxVirtQueuePairs", maxVirtQueuePairs, "virtioFeatures", virtioFeatures)
	funcLog.V(2).Info("CreateVDPADevice(): create VDPA device for VF")
	expectedDriver := vdpaTypeToDriver(vdpaType)
	if expectedDriver == "" {
		return fmt.Errorf("unknown VDPA device type: %s", vdpaType)
	}

	// Validate names + mandatory features (VERSION_1, ACCESS_PLATFORM) before any
	// create/delete side effects. mlx5 rejects feature provisioning without these.
	if err := constants.ValidateVirtioFeatures(virtioFeatures); err != nil {
		return fmt.Errorf("CreateVDPADevice(): invalid virtio features for device %s: %w", pciAddr, err)
	}
	featuresBitmap, err := constants.VirtioFeaturesToBitmap(virtioFeatures)
	if err != nil {
		return fmt.Errorf("CreateVDPADevice(): invalid virtio features for device %s: %w", pciAddr, err)
	}
	mgmtDev, err := v.netlinkLib.VDPAGetMGMTDevByBusAndName(constants.BusPci, pciAddr)
	if err != nil {
		funcLog.V(2).Info("CreateVDPADevice(): unable to get VDPA management device, skipping hw validation", "error", err)
	} else {
		if mgmtDev.MaxVQS > 0 {
			maxAllowedPairs := int((mgmtDev.MaxVQS - 1) / 2)
			if maxVirtQueuePairs > maxAllowedPairs {
				return fmt.Errorf("maxVirtQueuePairs(%d) exceeds hardware maximum(%d) for device %s (max_supported_vqs=%d)",
					maxVirtQueuePairs, maxAllowedPairs, pciAddr, mgmtDev.MaxVQS)
			}
		}
		// Check requested features are a subset of what the NIC reports as supported.
		// &^ = "bits in left that are NOT in right" → unsupported requested bits.
		if featuresBitmap != 0 && mgmtDev.SupportedFeatures != 0 {
			unsupported := featuresBitmap &^ mgmtDev.SupportedFeatures
			if unsupported != 0 {
				return fmt.Errorf("requested virtio features %#x include features not supported by device %s (unsupported: %#x)",
					featuresBitmap, pciAddr, unsupported)
			}
		}
	}

	// Replace any existing device only after validation succeeded, so a bad
	// feature list cannot leave the VF without a vDPA device.
	_, err = v.netlinkLib.VDPAGetDevByName(expectedVDPAName)
	if err == nil {
		funcLog.V(2).Info("CreateVDPADevice(): replacing existing VDPA device")
		if err := v.DeleteVDPADevice(pciAddr); err != nil {
			funcLog.Error(err, "CreateVDPADevice(): fail to delete existing VDPA device before recreate")
			return err
		}
	} else if !errors.Is(err, syscall.ENODEV) {
		funcLog.Error(err, "CreateVDPADevice(): fail to check if VDPA device exist")
		return err
	}

	// first try to create VDPA device with MaxVQP parameter set to 32 to exactly match HW offloading use-case with the
	// old swtichdev implementation. Create device without MaxVQP parameter if it is not supported.
	// When Features is set, ENOTSUP usually means the feature set was rejected (e.g. missing
	// ACCESS_PLATFORM) — do not treat that as "MaxVQP unsupported" and retry blindly.
	if err := v.netlinkLib.VDPANewDev(expectedVDPAName, constants.BusPci, pciAddr,
		netlink.VDPANewDevParams{MaxVQP: uint16(maxVirtQueuePairs), Features: featuresBitmap}); err != nil {
		if !errors.Is(err, syscall.ENOTSUP) || featuresBitmap != 0 {
			funcLog.Error(err, "CreateVDPADevice(): fail to create VDPA device with MaxVQP parameter",
				"featuresBitmap", fmt.Sprintf("%#x", featuresBitmap))
			return err
		}
		funcLog.V(2).Info("failed to create VDPA device with MaxVQP parameter, try without it")
		if err := v.netlinkLib.VDPANewDev(expectedVDPAName, constants.BusPci, pciAddr,
			netlink.VDPANewDevParams{}); err != nil {
			funcLog.Error(err, "CreateVDPADevice(): fail to create VDPA device without MaxVQP parameter")
			return err
		}
	}
	err = v.kernel.BindDriverByBusAndDevice(constants.BusVdpa, expectedVDPAName, expectedDriver)
	if err != nil {
		funcLog.Error(err, "CreateVDPADevice(): fail to bind VDPA device to the driver")
		return err
	}
	return nil
}

// DeleteVDPADevice removes VDPA device for provided pci address
// pciAddr - PCI address of the VF
func (v *vdpa) DeleteVDPADevice(pciAddr string) error {
	expectedVDPAName := generateVDPADevName(pciAddr)
	funcLog := log.Log.WithValues("device", pciAddr, "name", expectedVDPAName)
	funcLog.V(2).Info("DeleteVDPADevice(): delete VDPA device for VF")

	if err := v.netlinkLib.VDPADelDev(expectedVDPAName); err != nil {
		if errors.Is(err, syscall.ENODEV) {
			funcLog.V(2).Info("DeleteVDPADevice(): VDPA device not found")
			return nil
		}
		if errors.Is(err, syscall.ENOENT) {
			funcLog.V(2).Info("DeleteVDPADevice(): VDPA module is not loaded")
			return nil
		}
		funcLog.Error(err, "DeleteVDPADevice(): fail to remove VDPA device")
		return err
	}
	return nil
}

// DiscoverVDPAType returns type of existing VDPA device for VF,
// returns empty string if VDPA device not found or unknown driver is in use
// pciAddr - PCI address of the VF
func (v *vdpa) DiscoverVDPAType(pciAddr string) string {
	expectedVDPAName := generateVDPADevName(pciAddr)
	funcLog := log.Log.WithValues("device", pciAddr, "name", expectedVDPAName)
	_, err := v.netlinkLib.VDPAGetDevByName(expectedVDPAName)
	if err != nil {
		if errors.Is(err, syscall.ENODEV) {
			return ""
		}
		if errors.Is(err, syscall.ENOENT) {
			funcLog.V(2).Info("DiscoverVDPAType(): VDPA module is not loaded")
			return ""
		}
		funcLog.Error(err, "DiscoverVDPAType(): unable to get VF VDPA devices")
		return ""
	}
	driverName, err := v.kernel.GetDriverByBusAndDevice(constants.BusVdpa, expectedVDPAName)
	if err != nil {
		funcLog.Error(err, "DiscoverVDPAType(): unable to get driver info for VF VDPA devices")
		return ""
	}
	if driverName == "" {
		funcLog.V(2).Info("DiscoverVDPAType(): VDPA device has no driver")
		return ""
	}
	vdpaType := vdpaDriverToType(driverName)
	if vdpaType == "" {
		funcLog.Error(nil, "DiscoverVDPAType(): WARNING: unknown VDPA device type for VF, ignore")
	}
	return vdpaType
}

// DiscoverVDPAMaxVirtQueuePairs returns the current max virtqueue pairs
// for an existing VDPA device, computed as (MaxVQS - 1) / 2.
// Returns 0 if the device is not found or MaxVQS is not available.
func (v *vdpa) DiscoverVDPAMaxVirtQueuePairs(pciAddr string) int {
	expectedVDPAName := generateVDPADevName(pciAddr)
	funcLog := log.Log.WithValues("device", pciAddr, "name", expectedVDPAName)
	dev, err := v.netlinkLib.VDPAGetDevByName(expectedVDPAName)
	if err != nil {
		funcLog.V(2).Info("DiscoverVDPAMaxVirtQueuePairs(): unable to get VDPA device", "error", err)
		return 0
	}
	if dev.MaxVQS < 3 {
		funcLog.V(2).Info("DiscoverVDPAMaxVirtQueuePairs(): MaxVQS too small", "MaxVQS", dev.MaxVQS)
		return 0
	}
	pairs := int((dev.MaxVQS - 1) / 2)
	funcLog.V(2).Info("DiscoverVDPAMaxVirtQueuePairs(): discovered", "MaxVQS", dev.MaxVQS, "maxVirtQueuePairs", pairs)
	return pairs
}

// DiscoverVDPAMaxSupportedVirtQueuePairs returns the hardware-maximum
// virtqueue pairs from the VDPA management device, computed as (MaxVQS - 1) / 2.
// Returns 0 if the management device is not available.
func (v *vdpa) DiscoverVDPAMaxSupportedVirtQueuePairs(pciAddr string) int {
	funcLog := log.Log.WithValues("device", pciAddr)
	mgmtDev, err := v.netlinkLib.VDPAGetMGMTDevByBusAndName(constants.BusPci, pciAddr)
	if err != nil {
		funcLog.V(2).Info("DiscoverVDPAMaxSupportedVirtQueuePairs(): unable to get VDPA management device", "error", err)
		return 0
	}
	if mgmtDev.MaxVQS < 3 {
		funcLog.V(2).Info("DiscoverVDPAMaxSupportedVirtQueuePairs(): MaxVQS too small", "MaxVQS", mgmtDev.MaxVQS)
		return 0
	}
	pairs := int((mgmtDev.MaxVQS - 1) / 2)
	funcLog.V(2).Info("DiscoverVDPAMaxSupportedVirtQueuePairs(): discovered hardware max", "MaxVQS", mgmtDev.MaxVQS, "maxSupportedPairs", pairs)
	return pairs
}

// DiscoverVDPAVirtioFeatures returns the known virtio feature names currently
// configured on an existing VDPA device. Returns nil if the device is not found
// or feature information is unavailable.
func (v *vdpa) DiscoverVDPAVirtioFeatures(pciAddr string) []string {
	expectedVDPAName := generateVDPADevName(pciAddr)
	funcLog := log.Log.WithValues("device", pciAddr, "name", expectedVDPAName)
	cfg, err := v.netlinkLib.VDPAGetDevConfigByName(expectedVDPAName)
	if err != nil {
		funcLog.V(2).Info("DiscoverVDPAVirtioFeatures(): unable to get VDPA device config", "error", err)
		return nil
	}
	features := constants.VirtioBitmapToFeatures(cfg.Features)
	funcLog.V(2).Info("DiscoverVDPAVirtioFeatures(): discovered",
		"features", features, "bitmap", fmt.Sprintf("%#x", cfg.Features))
	return features
}

// generates predictable name for VDPA device, example: vpda:0000:03:00.1
func generateVDPADevName(pciAddr string) string {
	return "vdpa:" + pciAddr
}

// vdpa type to driver name conversion
func vdpaTypeToDriver(vdpaType string) string {
	switch vdpaType {
	case constants.VdpaTypeVhost:
		return VhostVdpaDriver
	case constants.VdpaTypeVirtio:
		return VirtioVdpaDriver
	default:
		return ""
	}
}

// vdpa driver name to type conversion
func vdpaDriverToType(driver string) string {
	switch driver {
	case VhostVdpaDriver:
		return constants.VdpaTypeVhost
	case VirtioVdpaDriver:
		return constants.VdpaTypeVirtio
	default:
		return ""
	}
}
