package inferyard

func (s *studioJSONScanner) parseRequests() ([]StudioRequest, error) {
	empty, err := s.openArray()
	if err != nil {
		return nil, err
	}
	if empty {
		return []StudioRequest{}, nil
	}
	out := make([]StudioRequest, 0, 16)
	for {
		var item StudioRequest
		if err := s.parseRequest(&item); err != nil {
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

func (s *studioJSONScanner) parseRequest(out *StudioRequest) error {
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
			case "case_id":
				if err = markBit(&seen, 1<<0); err == nil {
					out.CaseID, err = s.readString(false)
				}
			case "category_label":
				if err = markBit(&seen, 1<<1); err == nil {
					out.CategoryLabel, err = s.readString(false)
				}
			case "state":
				if err = markBit(&seen, 1<<2); err == nil {
					out.State, err = s.readString(false)
				}
			case "quality":
				if err = markBit(&seen, 1<<3); err == nil {
					out.Quality, err = s.readNullableString(false)
				}
			case "latency_ms":
				if err = markBit(&seen, 1<<4); err == nil {
					out.LatencyMS, err = s.readNullableFloat64()
				}
			case "prompt":
				if err = markBit(&seen, 1<<5); err == nil {
					out.Prompt, err = s.readStringPtr(true)
				}
			case "response":
				if err = markBit(&seen, 1<<6); err == nil {
					out.Response, err = s.readNullableString(true)
				}
			case "reference_answer":
				if err = markBit(&seen, 1<<7); err == nil {
					out.ReferenceAnswer, err = s.readNullableString(true)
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
	if seen&0x1f != 0x1f {
		return errInvalidStudioReport
	}
	return nil
}

func (s *studioJSONScanner) parseSVGOutputs() ([]StudioSVGOutput, error) {
	empty, err := s.openArray()
	if err != nil || empty {
		return nil, errInvalidStudioReport
	}
	out := make([]StudioSVGOutput, 0, 1)
	for {
		var item StudioSVGOutput
		if err := s.parseSVGOutput(&item); err != nil {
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

func (s *studioJSONScanner) parseSVGOutput(out *StudioSVGOutput) error {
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
			case "case_id":
				if err = markBit(&seen, 1<<0); err == nil {
					out.CaseID, err = s.readString(false)
				}
			case "prompt":
				if err = markBit(&seen, 1<<1); err == nil {
					out.Prompt, err = s.readString(false)
				}
			case "status":
				if err = markBit(&seen, 1<<2); err == nil {
					out.Status, err = s.readString(false)
				}
			case "svg":
				if err = markBit(&seen, 1<<3); err == nil {
					out.SVG, err = s.readNullableString(false)
				}
			case "bytes":
				if err = markBit(&seen, 1<<4); err == nil {
					out.Bytes, err = s.readInt64(false)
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
