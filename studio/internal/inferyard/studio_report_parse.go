package inferyard

import (
	"bytes"
	"math"
	"unicode/utf8"
)

type studioThroughputPresence struct {
	hasDecodeVal    bool
	hasDecodeReason bool
}

func markBit[T ~uint8 | ~uint16](seen *T, bit T) error {
	if *seen&bit != 0 {
		return errDuplicateJSONKey
	}
	*seen |= bit
	return nil
}

func parseStudioReportBytes(raw []byte) (StudioReport, []studioThroughputPresence, error) {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || data[0] != '{' {
		return StudioReport{}, nil, errStdoutNotObject
	}
	if !utf8.Valid(data) {
		return StudioReport{}, nil, errInvalidUTF8
	}
	s := studioJSONScanner{data: data}
	var report StudioReport
	tpMeta, err := s.parseReport(&report)
	if err != nil {
		return StudioReport{}, nil, err
	}
	s.skipWS()
	if s.pos != len(s.data) {
		return StudioReport{}, nil, errTrailingJSON
	}
	return report, tpMeta, nil
}

func (s *studioJSONScanner) parseReport(out *StudioReport) ([]studioThroughputPresence, error) {
	empty, err := s.openObject()
	if err != nil {
		return nil, err
	}
	var seen uint8
	var tpMeta []studioThroughputPresence
	if !empty {
		for {
			key, err := s.readKey()
			if err != nil {
				return nil, err
			}
			switch string(key) {
			case "schema_version":
				if err = markBit(&seen, 1<<0); err == nil {
					var v int64
					if v, err = s.readInt64(false); err == nil {
						if v > math.MaxInt {
							return nil, errInvalidStudioReport
						}
						out.SchemaVersion = int(v)
					}
				}
			case "kind":
				if err = markBit(&seen, 1<<1); err == nil {
					out.Kind, err = s.readString(false)
				}
			case "runs":
				if err = markBit(&seen, 1<<2); err == nil {
					out.Runs, tpMeta, err = s.parseRuns()
				}
			default:
				return nil, errInvalidStudioReport
			}
			if err != nil {
				return nil, err
			}
			more, err := s.afterObjectValue()
			if err != nil {
				return nil, err
			}
			if !more {
				break
			}
		}
	}
	if seen != 0x7 {
		return nil, errInvalidStudioReport
	}
	return tpMeta, nil
}

func (s *studioJSONScanner) parseRuns() ([]StudioRun, []studioThroughputPresence, error) {
	empty, err := s.openArray()
	if err != nil || empty {
		return nil, nil, errInvalidStudioReport
	}
	runs := make([]StudioRun, 0, 4)
	tpMeta := make([]studioThroughputPresence, 0, 4)
	for {
		var run StudioRun
		meta, err := s.parseRun(&run)
		if err != nil {
			return nil, nil, err
		}
		runs = append(runs, run)
		tpMeta = append(tpMeta, meta)
		more, err := s.afterArrayElem()
		if err != nil {
			return nil, nil, err
		}
		if !more {
			break
		}
	}
	return runs, tpMeta, nil
}

func (s *studioJSONScanner) parseRun(out *StudioRun) (studioThroughputPresence, error) {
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
			case "source":
				if err = markBit(&seen, 1<<0); err == nil {
					err = s.parseSource(&out.Source)
				}
			case "model":
				if err = markBit(&seen, 1<<1); err == nil {
					out.Model, err = s.readString(false)
				}
			case "threads":
				if err = markBit(&seen, 1<<2); err == nil {
					out.Threads, err = s.readNullableInt64(false)
				}
			case "context_size":
				if err = markBit(&seen, 1<<3); err == nil {
					out.ContextSize, err = s.readNullableInt64(true)
				}
			case "diagnostic":
				if err = markBit(&seen, 1<<4); err == nil {
					out.Diagnostic, err = s.readBool()
				}
			case "facets":
				if err = markBit(&seen, 1<<5); err == nil {
					err = s.parseFacets(&out.Facets)
				}
			case "profile":
				if err = markBit(&seen, 1<<6); err == nil {
					err = s.parseProfile(&out.Profile)
				}
			case "summary":
				if err = markBit(&seen, 1<<7); err == nil {
					err = s.parseSummary(&out.Summary)
				}
			case "dashboard":
				if err = markBit(&seen, 1<<8); err == nil {
					tpMeta, err = s.parseDashboard(&out.Dashboard)
				}
			case "requests":
				if err = markBit(&seen, 1<<9); err == nil {
					out.Requests, err = s.parseRequests()
				}
			case "svg_outputs":
				if err = markBit(&seen, 1<<10); err == nil {
					out.SVGOutputs, err = s.parseSVGOutputs()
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
	const reqMask uint16 = (1 << 0) | (1 << 1) | (1 << 2) | (1 << 4) | (1 << 5) | (1 << 6) | (1 << 7) | (1 << 8) | (1 << 9)
	if seen&reqMask != reqMask {
		return studioThroughputPresence{}, errInvalidStudioReport
	}
	return tpMeta, nil
}

func (s *studioJSONScanner) parseSource(out *StudioSource) error {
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
			case "run_id":
				if err = markBit(&seen, 1<<0); err == nil {
					out.RunID, err = s.readString(false)
				}
			case "path":
				if err = markBit(&seen, 1<<1); err == nil {
					out.Path, err = s.readString(false)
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
	if seen != 0x3 {
		return errInvalidStudioReport
	}
	return nil
}

func (s *studioJSONScanner) parseFacets(out *StudioFacets) error {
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
			case "bundle_label":
				if err = markBit(&seen, 1<<0); err == nil {
					out.BundleLabel, err = s.readString(false)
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
	if seen != 0x1 {
		return errInvalidStudioReport
	}
	return nil
}

func (s *studioJSONScanner) parseProfile(out *StudioProfile) error {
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
			case "title":
				if err = markBit(&seen, 1<<0); err == nil {
					out.Title, err = s.readNullableString(false)
				}
			case "engine":
				if err = markBit(&seen, 1<<1); err == nil {
					err = s.parseEngine(&out.Engine)
				}
			case "machine":
				if err = markBit(&seen, 1<<2); err == nil {
					err = s.parseMachine(&out.Machine)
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

func (s *studioJSONScanner) parseEngine(out *StudioEngine) error {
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
			case "binary_path":
				if err = markBit(&seen, 1<<0); err == nil {
					out.BinaryPath, err = s.readNullableString(false)
				}
			case "adapter":
				if err = markBit(&seen, 1<<1); err == nil {
					out.Adapter, err = s.readString(false)
				}
			case "backend":
				if err = markBit(&seen, 1<<2); err == nil {
					out.Backend, err = s.readString(false)
				}
			case "family":
				if err = markBit(&seen, 1<<3); err == nil {
					out.Family, err = s.readNullableString(false)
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
	if seen&0x7 != 0x7 {
		return errInvalidStudioReport
	}
	return nil
}

func (s *studioJSONScanner) parseMachine(out *StudioMachine) error {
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
			case "cpu":
				if err = markBit(&seen, 1<<0); err == nil {
					out.CPU, err = s.readNullableString(false)
				}
			case "logical_cpus":
				if err = markBit(&seen, 1<<1); err == nil {
					out.LogicalCPUs, err = s.readNullableInt64(false)
				}
			case "memory_total_bytes":
				if err = markBit(&seen, 1<<2); err == nil {
					out.MemoryTotalBytes, err = s.readNullableInt64(false)
				}
			case "gpu":
				if err = markBit(&seen, 1<<3); err == nil {
					out.GPU, err = s.readNullableString(false)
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
	if seen&0x7 != 0x7 {
		return errInvalidStudioReport
	}
	return nil
}

func (s *studioJSONScanner) parseSummary(out *StudioSummary) error {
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
			case "completion_rate":
				if err = markBit(&seen, 1<<0); err == nil {
					err = s.parseCounts(&out.CompletionRate)
				}
			case "stop_reason":
				if err = markBit(&seen, 1<<1); err == nil {
					out.StopReason, err = s.readString(false)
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
	if seen != 0x3 {
		return errInvalidStudioReport
	}
	return nil
}
