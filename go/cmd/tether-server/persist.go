package main

import (
	"encoding/json"
	"os"
)

type persistedState struct {
	Flows  []Flow     `json:"flows"`
	Errors []ErrEntry `json:"errors"`
}

func savePath(path string) error {
	return nil // unused; saveState below
}

func saveState(path string, rec *FlowRecorder, live *Live) error {
	st := persistedState{
		Flows:  rec.Snapshot(),
		Errors: live.Snapshot().ErrorsRecent,
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(st); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func loadState(path string, rec *FlowRecorder, live *Live) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	var st persistedState
	if err := json.NewDecoder(f).Decode(&st); err != nil {
		return err
	}
	for _, fl := range st.Flows {
		rec.Add(fl)
	}
	// Errors restored into Live's ring (best-effort, just append; ring overflows handle the cap).
	for _, e := range st.Errors {
		live.AddError(e.Proto, e.Dst, e.Error)
	}
	return nil
}
