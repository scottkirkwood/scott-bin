package main

import (
	"strings"
)

// ReorganizeOptions controls how the bookmark tree is reorganized.
type ReorganizeOptions struct {
	PromoteMeFolder bool
	MergeDuplicates bool
	NormalizeTitles bool
}

// DefaultReorganizeOptions returns the standard reorganization settings.
func DefaultReorganizeOptions() ReorganizeOptions {
	return ReorganizeOptions{
		PromoteMeFolder: true,
		MergeDuplicates: true,
		NormalizeTitles: true,
	}
}

var titleRenames = map[string]string{
	"3dprint":     "3D Print",
	"go":          "Go",
	"webdev":      "Webdev",
	"sip":         "SIP",
	"barbot":      "Barbot",
	"airplane":    "Airplane",
	"arduino":     "Arduino",
	"keebs":       "Keyboards",
	"stores":      "Stores",
	"typing":      "Typing",
	"games":       "Games",
	"pay":         "Pay",
	"misc":        "Misc",
	"car":         "Car",
	"boat":        "Boats",
	"efoil":       "eFoil",
	"competition": "Competition",
	"ideas":       "Ideas",
}

// Reorganize cleans up folder hierarchy by promoting "Me" into "Bookmarks bar",
// consolidating scattered duplicate categories, merging same-named sibling folders,
// and normalizing folder names.
func Reorganize(doc *BookmarkDoc, opts ReorganizeOptions) {
	if doc == nil || doc.Root == nil {
		return
	}

	bar := findChildFolder(doc.Root, "Bookmarks bar")
	if bar == nil {
		bar = doc.Root
	}

	if opts.PromoteMeFolder {
		promoteFolder(bar, "Me")
	}

	// Consolidate scattered categories under Bookmarks bar.
	// 1. Move "Design" under "Development" if both exist, or merge them.
	if dev := findChildFolder(bar, "Development"); dev != nil {
		if topDesign := detachChildFolder(bar, "Design"); topDesign != nil {
			mergeIntoFolder(dev, topDesign)
		}
	}

	// 2. Move Misc/Electronics into Electronics.
	if misc := findChildFolder(bar, "misc"); misc != nil {
		if miscElec := detachChildFolder(misc, "Electronics"); miscElec != nil {
			elec := ensureChildFolder(bar, "Electronics")
			mergeChildren(elec, miscElec)
		}
	}

	// 3. Group Diet and Covid under Health as subfolders.
	if health := findChildFolder(bar, "Health"); health != nil {
		for _, name := range []string{"Diet", "Covid"} {
			if sub := detachChildFolder(bar, name); sub != nil {
				mergeIntoFolder(health, sub)
			}
		}
	}

	// 4. Merge Paid into pay (which will be renamed to Pay & Finance or Pay).
	if paid := detachChildFolder(bar, "Paid"); paid != nil {
		pay := ensureChildFolder(bar, "Pay")
		mergeChildren(pay, paid)
	}

	// 5. Merge ToRead into Books.
	if toRead := detachChildFolder(bar, "ToRead"); toRead != nil {
		books := ensureChildFolder(bar, "Books")
		mergeIntoFolder(books, toRead)
	}

	if opts.NormalizeTitles {
		normalizeFolderTitles(doc.Root)
	}

	if opts.MergeDuplicates {
		mergeDuplicateSiblingFolders(doc.Root)
	}
}

func findChildFolder(parent *Node, title string) *Node {
	for _, c := range parent.Children {
		if c.IsFolder && strings.EqualFold(c.Title, title) {
			return c
		}
	}
	return nil
}

func detachChildFolder(parent *Node, title string) *Node {
	for i, c := range parent.Children {
		if c.IsFolder && strings.EqualFold(c.Title, title) {
			parent.Children = append(parent.Children[:i], parent.Children[i+1:]...)
			return c
		}
	}
	return nil
}

func ensureChildFolder(parent *Node, title string) *Node {
	if existing := findChildFolder(parent, title); existing != nil {
		return existing
	}
	f := &Node{IsFolder: true, Title: title}
	parent.Children = append(parent.Children, f)
	return f
}

func promoteFolder(parent *Node, childTitle string) {
	idx := -1
	var target *Node
	for i, c := range parent.Children {
		if c.IsFolder && strings.EqualFold(c.Title, childTitle) {
			idx = i
			target = c
			break
		}
	}
	if target == nil {
		return
	}
	// Replace the "Me" folder in-place with its children.
	newChildren := make([]*Node, 0, len(parent.Children)-1+len(target.Children))
	newChildren = append(newChildren, parent.Children[:idx]...)
	newChildren = append(newChildren, target.Children...)
	newChildren = append(newChildren, parent.Children[idx+1:]...)
	parent.Children = newChildren
}

func mergeIntoFolder(parent, sub *Node) {
	if existing := findChildFolder(parent, sub.Title); existing != nil {
		mergeChildren(existing, sub)
		return
	}
	parent.Children = append(parent.Children, sub)
}

func mergeChildren(dst, src *Node) {
	for _, c := range src.Children {
		if c.IsFolder {
			mergeIntoFolder(dst, c)
		} else {
			dst.Children = append(dst.Children, c)
		}
	}
}

func normalizeFolderTitles(folder *Node) {
	for _, c := range folder.Children {
		if c.IsFolder {
			if renamed, ok := titleRenames[strings.ToLower(c.Title)]; ok {
				c.Title = renamed
			}
			normalizeFolderTitles(c)
		}
	}
}

func mergeDuplicateSiblingFolders(folder *Node) {
	byName := make(map[string]*Node)
	kept := make([]*Node, 0, len(folder.Children))
	for _, c := range folder.Children {
		if !c.IsFolder {
			kept = append(kept, c)
			continue
		}
		key := strings.ToLower(c.Title)
		if existing, ok := byName[key]; ok {
			mergeChildren(existing, c)
		} else {
			byName[key] = c
			kept = append(kept, c)
		}
	}
	folder.Children = kept
	for _, c := range folder.Children {
		if c.IsFolder {
			mergeDuplicateSiblingFolders(c)
		}
	}
}
