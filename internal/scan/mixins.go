package scan

import (
	"fmt"
	"strings"
)

// mixinExpansionConfidence is the confidence of a synthesized model ->
// collaborator edge inferred through an acts_as_* macro. It is a real but
// two-hop-inferred relationship, so it sits at convention strength: above the
// blast/graph default floor (it surfaces) but below a directly-written
// association (a literal has_many would outrank it).
const mixinExpansionConfidence = 0.8

// isCollaboratorTarget reports whether a qualified name is a plain class the
// mixin wires the model to (Attachment, Watcher), as opposed to the macro's own
// helper modules. It rejects method references (`#`/`.`) and the InstanceMethods/
// ClassMethods mixin sub-modules, which carry behavior but are not the
// dependency a teardown audit cares about.
func isCollaboratorTarget(qualified string) bool {
	if strings.ContainsAny(qualified, "#.") {
		return false
	}
	seg := qualified
	if i := strings.LastIndex(seg, "::"); i >= 0 {
		seg = seg[i+2:]
	}
	if seg == "" || seg[0] < 'A' || seg[0] > 'Z' {
		return false
	}
	return seg != "InstanceMethods" && seg != "ClassMethods"
}

// expandMixins links every model to the collaborator classes an acts_as_* macro
// wires into it (acts_as_attachable -> Attachment). The model calls the macro
// and the macro's body names the class, so no text of the model shows the link.
//
// It works from the links in the index, not from the files just parsed: the
// model, the macro and the class are most often in files the update leaves
// alone. It owns its links, the composes ones without a line, and writes them
// all again.
func (h *harness) expandMixins() error {
	err := h.idx.InTx(h.ctx, func() error {
		if _, err := h.idx.DB().ExecContext(h.ctx, `DELETE FROM sense_edges
			WHERE kind = 'composes' AND line IS NULL AND confidence = ?`, mixinExpansionConfidence); err != nil {
			return err
		}
		collaborators, err := h.macroCollaborators()
		if err != nil {
			return err
		}
		for macro, classes := range collaborators {
			for _, class := range classes {
				// A link the model's own text writes stays as it is.
				res, err := h.idx.DB().ExecContext(h.ctx, `INSERT OR IGNORE INTO sense_edges
					(source_id, target_id, kind, file_id, confidence)
					SELECT DISTINCT m.id, ?, 'composes', m.file_id, ?
					FROM sense_edges e JOIN sense_symbols m ON m.id = e.source_id
					WHERE e.target_id = ? AND e.line IS NOT NULL AND m.id <> ?`,
					class, mixinExpansionConfidence, macro, class)
				if err != nil {
					return err
				}
				n, _ := res.RowsAffected()
				h.edges += int(n)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("expand mixins: %w", err)
	}
	return nil
}

// macroCollaborators returns the classes each acts_as_* macro names, by the
// macro's symbol id.
func (h *harness) macroCollaborators() (map[int64][]int64, error) {
	rows, err := h.idx.DB().QueryContext(h.ctx, `SELECT DISTINCT m.id, t.id, t.qualified
		FROM sense_symbols m
		JOIN sense_edges e ON e.source_id = m.id
		JOIN sense_symbols t ON t.id = e.target_id
		WHERE m.name GLOB 'acts_as_*' AND e.line IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]int64{}
	for rows.Next() {
		var macro, class int64
		var qualified string
		if err := rows.Scan(&macro, &class, &qualified); err != nil {
			return nil, err
		}
		if isCollaboratorTarget(qualified) {
			out[macro] = append(out[macro], class)
		}
	}
	return out, rows.Err()
}
