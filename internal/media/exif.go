package media

import (
	"bytes"
	"encoding/binary"
)

// exifOrientation reads how a phone held the camera (tag 0x0112 of the first
// directory in the APP1 segment). Anything unexpected means 1, upright.
func exifOrientation(jpeg []byte) int {
	for i := 2; i+4 <= len(jpeg) && jpeg[i] == 0xFF; {
		marker, size := jpeg[i+1], int(binary.BigEndian.Uint16(jpeg[i+2:]))
		if marker == 0xDA || size < 2 || i+2+size > len(jpeg) { // the image data starts
			return 1
		}
		segment := jpeg[i+4 : i+2+size]
		if marker == 0xE1 && bytes.HasPrefix(segment, []byte("Exif\x00\x00")) {
			return tiffOrientation(segment[6:])
		}
		i += 2 + size
	}
	return 1
}

func tiffOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder = binary.BigEndian
	if string(tiff[:2]) == "II" {
		order = binary.LittleEndian
	}
	start := int64(order.Uint32(tiff[4:]))
	if start+2 > int64(len(tiff)) {
		return 1
	}
	directory := tiff[start:]
	entries := int(order.Uint16(directory))
	for i := range entries {
		at := 2 + 12*i
		if at+12 > len(directory) {
			return 1
		}
		if order.Uint16(directory[at:]) == 0x0112 {
			if value := int(order.Uint16(directory[at+8:])); value >= 1 && value <= 8 {
				return value
			}
			return 1
		}
	}
	return 1
}
