package consts

import (
	"fmt"
	"sort"
)

// VirtioFeaturesBitPosition maps virtio feature names to their bit positions
// as defined by the virtio specification.
var VirtioFeaturesBitPosition = map[string]int{
	// virtio-net features
	"VIRTIO_NET_F_CSUM":                0,
	"VIRTIO_NET_F_GUEST_CSUM":          1,
	"VIRTIO_NET_F_CTRL_GUEST_OFFLOADS": 2,
	"VIRTIO_NET_F_MTU":                 3,
	"VIRTIO_NET_F_MAC":                 5,
	"VIRTIO_NET_F_GUEST_TSO4":          7,
	"VIRTIO_NET_F_GUEST_TSO6":          8,
	"VIRTIO_NET_F_GUEST_ECN":           9,
	"VIRTIO_NET_F_GUEST_UFO":           10,
	"VIRTIO_NET_F_HOST_TSO4":           11,
	"VIRTIO_NET_F_HOST_TSO6":           12,
	"VIRTIO_NET_F_HOST_ECN":            13,
	"VIRTIO_NET_F_HOST_UFO":            14,
	"VIRTIO_NET_F_MRG_RXBUF":           15,
	"VIRTIO_NET_F_STATUS":              16,
	"VIRTIO_NET_F_CTRL_VQ":             17,
	"VIRTIO_NET_F_CTRL_RX":             18,
	"VIRTIO_NET_F_CTRL_VLAN":           19,
	"VIRTIO_NET_F_CTRL_RX_EXTRA":       20,
	"VIRTIO_NET_F_GUEST_ANNOUNCE":      21,
	"VIRTIO_NET_F_MQ":                  22,
	"VIRTIO_NET_F_CTRL_MAC_ADDR":       23,
	"VIRTIO_NET_F_HOST_USO":            56,
	"VIRTIO_NET_F_HASH_REPORT":         57,
	"VIRTIO_NET_F_RSS":                 60,
	"VIRTIO_NET_F_SPEED_DUPLEX":        63,
	// general virtio features
	"VIRTIO_F_NOTIFY_ON_EMPTY":    24,
	"VIRTIO_F_ANY_LAYOUT":         27,
	"VIRTIO_F_RING_INDIRECT_DESC": 28,
	"VIRTIO_F_RING_EVENT_IDX":     29,
	"VIRTIO_F_VERSION_1":          32,
	"VIRTIO_F_ACCESS_PLATFORM":    33,
	"VIRTIO_F_RING_PACKED":        34,
	"VIRTIO_F_IN_ORDER":           35,
	"VIRTIO_F_ORDER_PLATFORM":     36,
	"VIRTIO_F_SR_IOV":             37,
	"VIRTIO_F_NOTIFICATION_DATA":  38,
}

// MandatoryVirtioFeatures must be present whenever virtioFeatures is provisioned.
// mlx5 (and other modern vDPA parents) reject device creation without these bits
// when VDPA_ATTR_DEV_FEATURES is set (see mlx5_vdpa_dev_add).
var MandatoryVirtioFeatures = []string{
	"VIRTIO_F_VERSION_1",
	"VIRTIO_F_ACCESS_PLATFORM",
}

// ValidateVirtioFeatures checks that all names are known and, when the list is
// non-empty, that MandatoryVirtioFeatures are included.
func ValidateVirtioFeatures(features []string) error {
	if len(features) == 0 {
		return nil
	}
	if _, err := VirtioFeaturesToBitmap(features); err != nil {
		return err
	}
	present := make(map[string]bool, len(features))
	for _, name := range features {
		present[name] = true
	}
	var missing []string
	for _, req := range MandatoryVirtioFeatures {
		if !present[req] {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("virtioFeatures must include mandatory features %v when set (missing: %v)",
			MandatoryVirtioFeatures, missing)
	}
	return nil
}

// VirtioFeaturesToBitmap converts a list of virtio feature names to a uint64 bitmask.
// Returns an error if any feature name is not in VirtioFeaturesBitPosition.
func VirtioFeaturesToBitmap(features []string) (uint64, error) {
	var bitmap uint64
	for _, name := range features {
		bit, ok := VirtioFeaturesBitPosition[name]
		if !ok {
			return 0, fmt.Errorf("unknown virtio feature name: %q", name)
		}
		bitmap |= 1 << uint(bit)
	}
	return bitmap, nil
}

// VirtioBitmapToFeatures converts a uint64 bitmask to a sorted list of known
// virtio feature names. Bits that are not in VirtioFeaturesBitPosition are ignored.
func VirtioBitmapToFeatures(bitmap uint64) []string {
	if bitmap == 0 {
		return nil
	}
	names := make([]string, 0)
	for name, bit := range VirtioFeaturesBitPosition {
		if bitmap&(1<<uint(bit)) != 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// VirtioFeaturesEqual returns true if two virtio feature name lists represent
// the same set of features regardless of order or duplicates.
func VirtioFeaturesEqual(a, b []string) bool {
	aBits, aErr := VirtioFeaturesToBitmap(a)
	bBits, bErr := VirtioFeaturesToBitmap(b)
	if aErr != nil || bErr != nil {
		return false
	}
	return aBits == bBits
}

// VirtioFeaturesSubset reports whether every feature in desired is present in
// current. Guest negotiation may add bits (e.g. MAC) to the live device; those extras are allowed.
// Unknown names in either list return false.
func VirtioFeaturesSubset(desired, current []string) bool {
	desiredBits, desiredErr := VirtioFeaturesToBitmap(desired)
	if desiredErr != nil {
		return false
	}
	if desiredBits == 0 {
		return true
	}
	currentBits, currentErr := VirtioFeaturesToBitmap(current)
	if currentErr != nil {
		return false
	}
	return desiredBits&^currentBits == 0
}
