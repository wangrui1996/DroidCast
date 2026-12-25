package transport

// ExtractH264ParameterSets extracts the latest SPS and PPS NAL units from an
// Annex-B H.264 access unit. The returned slices do not alias data.
func ExtractH264ParameterSets(data []byte) ([]byte, []byte) {
	var sps, pps []byte
	for i := 0; i+3 < len(data); {
		start, prefix := -1, 0
		if i+3 < len(data) && data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			start, prefix = i, 3
		} else if i+4 < len(data) && data[i] == 0 && data[i+1] == 0 && data[i+2] == 0 && data[i+3] == 1 {
			start, prefix = i, 4
		}
		if start < 0 {
			i++
			continue
		}

		nalStart := start + prefix
		next := len(data)
		for j := nalStart + 1; j+2 < len(data); j++ {
			if data[j] == 0 && data[j+1] == 0 && (data[j+2] == 1 ||
				(j+3 < len(data) && data[j+2] == 0 && data[j+3] == 1)) {
				next = j
				break
			}
		}
		end := next
		for end > nalStart && data[end-1] == 0 {
			end--
		}
		if nalStart < end {
			switch data[nalStart] & 0x1f {
			case 7:
				sps = append([]byte(nil), data[nalStart:end]...)
			case 8:
				pps = append([]byte(nil), data[nalStart:end]...)
			}
		}
		i = next
	}
	return sps, pps
}
