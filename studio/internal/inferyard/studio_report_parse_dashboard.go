package inferyard

func (s *studioJSONScanner) parseCounts(out *StudioCounts) error {
	empty, err := s.openObject()
	if err != nil {
		return err
	}
	var seen uint8
	if !empty {
		for {
			key, err := s.readKey()
			if err != nil {
				return err
			}
			switch string(key) {
			case "numerator":
				if err = markBit(&seen, 1<<0); err == nil {
					out.Numerator, err = s.readInt64Ptr(false)
				}
			case "denominator":
				if err = markBit(&seen, 1<<1); err == nil {
					out.Denominator, err = s.readInt64Ptr(false)
				}
			case "excluded":
				if err = markBit(&seen, 1<<2); err == nil {
					out.Excluded, err = s.readInt64Ptr(false)
				}
			default:
				return errInvalidStudioReport
			}
			if err != nil {
				return err
			}
			more, err := s.afterObjectValue()
			if err != nil {
				return err
			}
			if !more {
				break
			}
		}
	}
	if seen != 0x7 {
		return errInvalidStudioReport
	}
	return nil
}

func (s *studioJSONScanner) parseDashboard(out *StudioDashboard) (studioThroughputPresence, error) {
	empty, err := s.openObject()
	if err != nil {
		return studioThroughputPresence{}, err
	}
	var seen uint16
	var tpMeta studioThroughputPresence
	if !empty {
		for {
			key, err := s.readKey()
			if err != nil {
				return studioThroughputPresence{}, err
			}
			switch string(key) {
			case "quality":
				if err = markBit(&seen, 1<<0); err == nil {
					err = s.parseQuality(&out.Quality)
				}
			case "categories":
				if err = markBit(&seen, 1<<1); err == nil {
					out.Categories, err = s.parseCategories()
				}
			case "latency":
				if err = markBit(&seen, 1<<2); err == nil {
					err = s.parseLatency(&out.Latency)
				}
			case "sampled_peak_rss_bytes":
				if err = markBit(&seen, 1<<3); err == nil {
					out.SampledPeakRSSBytes, err = s.readNullableFloat64()
				}
			case "sampled_peak_rss_reason":
				if err = markBit(&seen, 1<<4); err == nil {
					out.SampledPeakRSSReason, err = s.readNullableString(false)
				}
			case "sampled_minimum_available_bytes":
				if err = markBit(&seen, 1<<5); err == nil {
					out.SampledMinimumAvailableBytes, err = s.readNullableFloat64()
				}
			case "minimum_available_reason":
				if err = markBit(&seen, 1<<6); err == nil {
					out.MinimumAvailableReason, err = s.readNullableString(false)
				}
			case "sampled_peak_gpu_memory_bytes":
				if err = markBit(&seen, 1<<7); err == nil {
					out.SampledPeakGPUMemoryBytes, err = s.readNullableFloat64()
				}
			case "sampled_peak_gpu_memory_reason":
				if err = markBit(&seen, 1<<8); err == nil {
					out.SampledPeakGPUMemoryReason, err = s.readNullableString(false)
				}
			case "throughput":
				if err = markBit(&seen, 1<<9); err == nil {
					tp := new(StudioThroughput)
					tpMeta, err = s.parseThroughput(tp)
					out.Throughput = tp
				}
			case "output_block_intervals":
				if err = markBit(&seen, 1<<10); err == nil {
					iv := new(StudioOutputBlockIntervals)
					err = s.parseOutputBlockIntervals(iv)
					out.OutputBlockIntervals = iv
				}
			default:
				return studioThroughputPresence{}, errInvalidStudioReport
			}
			if err != nil {
				return studioThroughputPresence{}, err
			}
			more, err := s.afterObjectValue()
			if err != nil {
				return studioThroughputPresence{}, err
			}
			if !more {
				break
			}
		}
	}
	const reqMask uint16 = 0x7f
	if seen&reqMask != reqMask {
		return studioThroughputPresence{}, errInvalidStudioReport
	}
	return tpMeta, nil
}

func (s *studioJSONScanner) parseQuality(out *StudioQuality) error {
	empty, err := s.openObject()
	if err != nil {
		return err
	}
	var seen uint8
	if !empty {
		for {
			key, err := s.readKey()
			if err != nil {
				return err
			}
			switch string(key) {
			case "numerator":
				if err = markBit(&seen, 1<<0); err == nil {
					out.Numerator, err = s.readInt64Ptr(false)
				}
			case "denominator":
				if err = markBit(&seen, 1<<1); err == nil {
					out.Denominator, err = s.readInt64Ptr(false)
				}
			case "excluded":
				if err = markBit(&seen, 1<<2); err == nil {
					out.Excluded, err = s.readInt64Ptr(false)
				}
			case "complete":
				if err = markBit(&seen, 1<<3); err == nil {
					out.Complete, err = s.readBool()
				}
			case "reason":
				if err = markBit(&seen, 1<<4); err == nil {
					out.Reason, err = s.readNullableString(false)
				}
			default:
				return errInvalidStudioReport
			}
			if err != nil {
				return err
			}
			more, err := s.afterObjectValue()
			if err != nil {
				return err
			}
			if !more {
				break
			}
		}
	}
	if seen != 0x1f {
		return errInvalidStudioReport
	}
	return nil
}

func (s *studioJSONScanner) parseCategories() ([]StudioCategory, error) {
	empty, err := s.openArray()
	if err != nil {
		return nil, err
	}
	if empty {
		return []StudioCategory{}, nil
	}
	out := make([]StudioCategory, 0, 4)
	for {
		var item StudioCategory
		if err := s.parseCategory(&item); err != nil {
			return nil, err
		}
		out = append(out, item)
		more, err := s.afterArrayElem()
		if err != nil {
			return nil, err
		}
		if !more {
			break
		}
	}
	return out, nil
}

func (s *studioJSONScanner) parseCategory(out *StudioCategory) error {
	empty, err := s.openObject()
	if err != nil {
		return err
	}
	var seen uint8
	if !empty {
		for {
			key, err := s.readKey()
			if err != nil {
				return err
			}
			switch string(key) {
			case "id":
				if err = markBit(&seen, 1<<0); err == nil {
					out.ID, err = s.readString(false)
				}
			case "label":
				if err = markBit(&seen, 1<<1); err == nil {
					out.Label, err = s.readString(false)
				}
			case "rate":
				if err = markBit(&seen, 1<<2); err == nil {
					err = s.parseCounts(&out.Rate)
				}
			default:
				return errInvalidStudioReport
			}
			if err != nil {
				return err
			}
			more, err := s.afterObjectValue()
			if err != nil {
				return err
			}
			if !more {
				break
			}
		}
	}
	if seen != 0x7 {
		return errInvalidStudioReport
	}
	return nil
}

func (s *studioJSONScanner) parseLatency(out *StudioLatency) error {
	empty, err := s.openObject()
	if err != nil {
		return err
	}
	var seen uint8
	if !empty {
		for {
			key, err := s.readKey()
			if err != nil {
				return err
			}
			switch string(key) {
			case "sample_count":
				if err = markBit(&seen, 1<<0); err == nil {
					out.SampleCount, err = s.readInt64Ptr(false)
				}
			case "excluded":
				if err = markBit(&seen, 1<<1); err == nil {
					out.Excluded, err = s.readInt64Ptr(false)
				}
			case "min":
				if err = markBit(&seen, 1<<2); err == nil {
					out.Min, err = s.readNullableFloat64()
				}
			case "p50":
				if err = markBit(&seen, 1<<3); err == nil {
					out.P50, err = s.readNullableFloat64()
				}
			case "p95":
				if err = markBit(&seen, 1<<4); err == nil {
					out.P95, err = s.readNullableFloat64()
				}
			case "max":
				if err = markBit(&seen, 1<<5); err == nil {
					out.Max, err = s.readNullableFloat64()
				}
			default:
				return errInvalidStudioReport
			}
			if err != nil {
				return err
			}
			more, err := s.afterObjectValue()
			if err != nil {
				return err
			}
			if !more {
				break
			}
		}
	}
	if seen != 0x3f {
		return errInvalidStudioReport
	}
	return nil
}

func (s *studioJSONScanner) parseThroughput(out *StudioThroughput) (studioThroughputPresence, error) {
	empty, err := s.openObject()
	if err != nil {
		return studioThroughputPresence{}, err
	}
	var seen uint8
	if !empty {
		for {
			key, err := s.readKey()
			if err != nil {
				return studioThroughputPresence{}, err
			}
			switch string(key) {
			case "requests_per_second":
				if err = markBit(&seen, 1<<0); err == nil {
					out.RequestsPerSecond, err = s.readNullableFloat64()
				}
			case "requests_per_second_reason":
				if err = markBit(&seen, 1<<1); err == nil {
					out.RequestsPerSecondReason, err = s.readNullableString(false)
				}
			case "output_tokens_per_second":
				if err = markBit(&seen, 1<<2); err == nil {
					out.OutputTokensPerSecond, err = s.readNullableFloat64()
				}
			case "output_tokens_per_second_reason":
				if err = markBit(&seen, 1<<3); err == nil {
					out.OutputTokensPerSecondReason, err = s.readNullableString(false)
				}
			case "goodput_per_second":
				if err = markBit(&seen, 1<<4); err == nil {
					out.GoodputPerSecond, err = s.readNullableFloat64()
				}
			case "goodput_per_second_reason":
				if err = markBit(&seen, 1<<5); err == nil {
					out.GoodputPerSecondReason, err = s.readNullableString(false)
				}
			case "decode_tokens_per_second":
				if err = markBit(&seen, 1<<6); err == nil {
					out.DecodeTokensPerSecond, err = s.readNullableFloat64()
				}
			case "decode_tokens_per_second_reason":
				if err = markBit(&seen, 1<<7); err == nil {
					out.DecodeTokensPerSecondReason, err = s.readNullableString(false)
				}
			default:
				return studioThroughputPresence{}, errInvalidStudioReport
			}
			if err != nil {
				return studioThroughputPresence{}, err
			}
			more, err := s.afterObjectValue()
			if err != nil {
				return studioThroughputPresence{}, err
			}
			if !more {
				break
			}
		}
	}
	if seen&0x3f != 0x3f {
		return studioThroughputPresence{}, errInvalidStudioReport
	}
	return studioThroughputPresence{
		hasDecodeVal:    seen&(1<<6) != 0,
		hasDecodeReason: seen&(1<<7) != 0,
	}, nil
}

func (s *studioJSONScanner) parseOutputBlockIntervals(out *StudioOutputBlockIntervals) error {
	empty, err := s.openObject()
	if err != nil {
		return err
	}
	var seen uint8
	if !empty {
		for {
			key, err := s.readKey()
			if err != nil {
				return err
			}
			switch string(key) {
			case "interval_count":
				if err = markBit(&seen, 1<<0); err == nil {
					out.IntervalCount, err = s.readInt64(false)
				}
			case "request_count":
				if err = markBit(&seen, 1<<1); err == nil {
					out.RequestCount, err = s.readInt64(false)
				}
			case "min":
				if err = markBit(&seen, 1<<2); err == nil {
					out.Min, err = s.readNullableFloat64()
				}
			case "p50":
				if err = markBit(&seen, 1<<3); err == nil {
					out.P50, err = s.readNullableFloat64()
				}
			case "p95":
				if err = markBit(&seen, 1<<4); err == nil {
					out.P95, err = s.readNullableFloat64()
				}
			case "p95_reason":
				if err = markBit(&seen, 1<<5); err == nil {
					out.P95Reason, err = s.readNullableString(false)
				}
			case "max":
				if err = markBit(&seen, 1<<6); err == nil {
					out.Max, err = s.readNullableFloat64()
				}
			case "reason":
				if err = markBit(&seen, 1<<7); err == nil {
					out.Reason, err = s.readNullableString(false)
				}
			default:
				return errInvalidStudioReport
			}
			if err != nil {
				return err
			}
			more, err := s.afterObjectValue()
			if err != nil {
				return err
			}
			if !more {
				break
			}
		}
	}
	if seen != 0xff {
		return errInvalidStudioReport
	}
	return nil
}
