package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

type termExtension struct {
	Word        string
	Source      string
	Explanation string
	Selected    bool
	Edited      bool
	Origin      string
}

const extensionListSQL = `(SELECT json_group_array(json_object('Origin',origin,'Edited',json(CASE WHEN edited THEN 'true' ELSE 'false' END),'Word',word,'Source',source_word,'Explanation',explanation,'Selected',json(CASE WHEN selected THEN 'true' ELSE 'false' END)) ORDER BY position) FROM term_extensions WHERE term_id=terms.id)`

func validExtensionWord(word string) bool {
	return word != "" && strings.TrimSpace(word) == word && utf8.RuneCountInString(word) <= 64 && !strings.ContainsAny(word, "\r\n")
}

func saveExtensions(tx *sql.Tx, change draftChange, replay bool) error {
	var encoded string
	if err := tx.QueryRow("SELECT "+extensionListSQL+" FROM terms WHERE id=?", change.ID).Scan(&encoded); err != nil {
		return err
	}
	var original []termExtension
	if err := json.Unmarshal([]byte(encoded), &original); err != nil {
		return err
	}
	if slices.Equal(original, change.Extensions) {
		return nil
	}
	if replay {
		return errDraftConflict
	}
	seen := map[string]bool{}
	for _, item := range change.Extensions {
		if !validExtensionWord(item.Word) || seen[item.Word] || (item.Source != "" && !validExtensionWord(item.Source)) || item.Word == item.Source {
			return errors.New("补充词无效或重复，请核对")
		}
		if item.Origin != "" && item.Origin != "model" && originLabel(item.Origin) == "" {
			return errors.New("释义来源无效")
		}
		seen[item.Word] = true
	}
	if _, err := tx.Exec("DELETE FROM term_extensions WHERE term_id=?", change.ID); err != nil {
		return err
	}
	for position, item := range change.Extensions {
		if _, err := tx.Exec("INSERT INTO term_extensions(term_id,position,word,source_word,explanation,selected,edited,origin) VALUES(?,?,?,?,?,?,?,?)", change.ID, position, item.Word, item.Source, item.Explanation, item.Selected, item.Edited, item.Origin); err != nil {
			return err
		}
	}
	return nil
}
