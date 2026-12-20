# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.10.0] - 2026-12-21

### Added
- **Document structure reading API**: `Page.Geometry` and `Document.PageGeometry` return the effective `/MediaBox`, `/CropBox` and normalized `/Rotate`, resolved through the page tree inheritance chain. `Page.Annotations` and `Document.Annotations` return text notes and links with decoded text strings, raw `/URI` targets and internal destinations resolved to 1-based page numbers (explicit destinations, named destinations in `/Dests` and `/Names /Dests` trees). `Document.Outline` returns the bookmark outline in depth-first order with 1-based levels and pages. `Document.Validate` checks page-tree, geometry and `/Annots` structure strictly while tolerating content-level anomalies that occur in real-world files.
- **`OpenReader` / `OpenReaderWithContext`** open a PDF from a caller-owned `io.ReadSeeker` without closing it; `Document.Path` reports `"<reader>"`.
- **Opt-in cross-reference relocation**: `OpenWithOptions`, `OpenFromBytesWithOptions` and `OpenReaderWithOptions` accept `OpenOptions{Repair: true}`. When the normal `startxref`/xref path fails, repair scans a bounded tail of the file for classic xref tables, xref streams and `startxref` offsets, validates each candidate with a strict, recovery-free parse, and adopts the newest structurally valid section. `Document.Repaired` reports whether repair was used. Strict opening remains the default.
- **Creator `TextAnnotation` options**: `SetRect` sets an explicit normalized icon rectangle, `SetName` sets `/NM`, `SetIcon` sets `/Name`, `SetModified` sets `/M`, and `SetFlags` sets `/F`. The writer also emits `/P` referencing the page for text annotations created through the page writer.
- **Incremental text annotation updates**: `AddTextAnnotationIncremental(pdf []byte, pageNum int, annot Annotation) ([]byte, error)` and `AddTextAnnotationIncrementalTo(dst io.Writer, src io.ReadSeeker, pageNum int, annot Annotation) error` append a text annotation to an existing page while keeping the original bytes as an exact prefix. The update rewrites the page object under its original object number and generation with all other entries preserved, adds the annotation object, and appends a new cross-reference section matching the input's newest section style (classic table or xref stream) with a trailer `/Prev` chain. Inputs are parsed in strict, recovery-free mode; encrypted PDFs (including password-protected PDFs and unsupported encryption algorithms) are rejected with `ErrUnsupportedFeature`, while structurally invalid PDFs and PDFs that require cross-reference repair return `ErrCorrupted`. The functions validate the annotation rectangle, fields and sizes, preserve `/Root`, `/Info`, `/ID` and custom trailer keys, drop `/XRefStm` from the new trailer, and keep existing digital signatures untouched (DocMDP permissions are not verified).

### Changed
- Requires Go 1.27 or newer (was Go 1.26).
- deps: golang.org/x/crypto v0.58.0 → v0.62.0, golang.org/x/net v0.61.0 → v0.65.0, golang.org/x/text v0.43.0 → v0.45.0, excelize v2.11.0 → v2.11.1, mscfb v1.0.9 → v1.0.10, pflag v1.0.10 → v1.1.0, yaml/v3 v3.0.5 → v3.0.6, efp v0.0.2 → v0.0.3-0.20260924042702-217b81952dec.

### Performance
- **Content-stream numbers are parsed directly** (#128, by @kari-pikkarainen): integer and real operands are converted with `strconv` instead of `fmt.Sscanf`. Parsing a mixed text and graphics stream allocates 39% fewer objects and 27% fewer bytes; extracting positioned text from every page of `testdata/pdfs/issue79/sample.pdf` is 41% faster with 36% fewer allocations.
- **Short numbers and keywords are lexed without heap buffers** (#132, by @kari-pikkarainen): the lexer gives each token 64 bytes of local storage, cutting a numeric-operand benchmark from 2,802 to 1,002 allocations and from 122,528 to 7,328 bytes. Table extraction over 67 ICDAR PDFs allocates 17–19% fewer objects in Stream, Lattice and Auto modes.
- **Adjacent glyphs reuse one geometry copy when merged into a run** (#133, by @kari-pikkarainen): merging 1,000 glyphs allocates 13 objects instead of 2,009; extracting text elements and image metadata from 67 ICDAR PDFs allocates 7.9% fewer bytes.
- **Table extraction parses each page once** (#134, by @kari-pikkarainen): the text and graphics passes share one operator stream. Lattice and Auto extraction over 67 ICDAR PDFs allocate about a third fewer bytes and 39% fewer objects; Stream is unchanged.
- **Strings and names are lexed without heap buffers** (#135, by @kari-pikkarainen): literal strings, hexadecimal strings and PDF names use 64 bytes of local storage in the lexer; reading 100 short tokens allocates 102 objects instead of 202.
- **Text extraction batches page operators** (#136, by @kari-pikkarainen): operators after the first 16 are kept in blocks with shared operand storage. A page with 512 text moves and draws allocates 30% fewer objects and 15% fewer bytes; positioned text over 24 financial pages allocates 22% fewer objects. Pages with long operand lists can allocate more bytes even though allocations fall.

## [0.9.11] - 2026-12-18

### Security
- **Crafted PDFs could exhaust the stack, memory or CPU** ([GHSA-fmjf-2q48-5cmv](https://github.com/coregx/gxpdf/security/advisories/GHSA-fmjf-2q48-5cmv), reported with fixes by @kari-pikkarainen). A file of a few kilobytes to a few megabytes could:
  - overflow the stack with deeply nested arrays or dictionaries, in objects or in content stream operands — nesting is now limited to 64 levels;
  - size an allocation with an object stream's `/N`, or panic with decreasing object offsets — `/N` is checked against the stream header and 100,000 objects, and offsets must not decrease;
  - declare more cross-reference entries across a `/Prev` chain than any one section may — the chain shares one budget of 2,000,000 entries;
  - panic in a ToUnicode CMap that ends inside a string escape;
  - copy the current path into every graphics state saved with `q` — the path is no longer saved, and 4,096 states are kept.

  Found while integrating these fixes:
  - object streams that need each other to decode recursed once per stream — 16 may nest;
  - a ToUnicode CMap repeating a full-width `bfrange` wrote 65,536 codes per line — every code is now written once;
  - a `/Contents` array naming one stream many times decoded it every time — the whole page, the spaces joining the parts included, shares one stream's 64 MiB limit;
  - a Form XObject whose content decoded past the stream limit was dropped from the page silently — extraction now fails with `ErrResourceLimitExceeded`;
  - an object stream that failed to load was loaded again for each object it holds — the failure is recorded;
  - nested Form XObjects ran a Form's operators up to 100,000 times, and nothing bounded the text runs of a page — a page now runs at most 10,000,000 operators in Forms and has at most 500,000 text runs;
  - merging a text run copied its text at every glyph, quadratic in the run;
  - lattice detection compared every ruling line intersection with every other: a 1,001 × 1,001 line grid in 87 KB was still running after two minutes — a page may have 100,000 intersections, and a table 250,000 cells;
  - table extraction read every text element of the page for each cell, and sorted the segments of a dashed rule with a bubble sort — both are now searched and sorted in n log n;
  - `Image.ToGoImage` and `SaveToFile` decoded a JPEG at the size its header claims, gigabytes from a header of a few bytes — 256 MiB of samples; on 32-bit platforms an image whose width × height overflows an `int` panicked.

  Limits added here are reported as an error wrapping `ErrResourceLimitExceeded`, except the graphics state stack: `q` saves past 4,096 and their matching restores are skipped and logged without failing the page. The limits on text runs, Form operators, ruling line intersections and table cells are at least ten times the largest values found on any page of a reference corpus of 898 files.

### Changed
- **`ExtractTablesWithOptions` returns `ErrResourceLimitExceeded` instead of skipping a table** that is past a processing limit, so a page that could not be processed is not mistaken for a page without tables. Other extraction errors still skip the table.

### Fixed
- **An object stream could stand in for objects the cross-reference table puts elsewhere.** Decoding an object stream cached every object it holds, so an object that a later incremental update replaced, or one the table does not list at all, was returned instead of the object the table names, depending on which object was read first. Only objects the table places in the stream are taken from it now, as pdf.js does.
- **Pages with an inline image could not be read.** The content-stream lexer tokenized the binary payload of an inline image (`BI ... ID <data> EI`) as operators, so the flate data of a sampled image failed the page with `unknown token "x"` — ICDAR 2013 `us-010.pdf` and `us-011a.pdf` failed every extraction this way. The payload is now skipped up to the `EI` that ends it; as the spec requires, that `EI` must be preceded by white space, so binary data that happens to contain those letters does not cut it short, and a payload with no `EI` ends the stream instead of failing it.
- **Streams whose `/Length` is missing or indirect failed to decode.** The scan-to-`endstream` fallback kept the end-of-line marker that follows the `stream` keyword in the data, so a flate stream began with `0x0A` before its `0x78 0x9C` header and every such stream failed with `zlib: invalid header` (`foo.pdf`, `detect_vertical_false.pdf`, and `electoral_roll.pdf`, which did not even open because its object stream failed). The marker after `stream` is now skipped. The marker before `endstream` is deliberately kept: without `/Length` it cannot be told from a last byte of `0x0A` that belongs to the data, and removing it corrupted three files that used to parse (`golang.pdf`, `gobook.0.pdf`, `us-031a.pdf`).

## [0.9.10] - 2026-10-22

### Fixed
- **An XRef stream could declare an unbounded number of entries** (#120). With `/W [0 0 0]` no entry data is consumed, so the data-length check never fired and the count from `/Index` or `/Size` alone decided the work: a 241-byte file could ask for 2^31 entries, about 370 GB of allocation. The entry count is now capped at 1,000,000 (the limit folio's reader uses); anything above it is an error, and zero-width streams within the limit still parse.

## [0.9.9] - 2026-10-22

### Fixed
- **Malformed XRef stream `/W` or `/Index` panicked** (#116, by @kari-pikkarainen): a `/W` or `/Index` entry that was not an integer (a name, string or real), an `/Index` with an odd number of values, or a negative `/W` width panicked while the document was opened. These are now reported as errors, as are a `/W` field wider than 8 bytes, a negative `/Index` start or count, and an `/Index` that is not an array (previously ignored). Files that used to open parse exactly as before.

### Security
- [GHSA-8g65-h4j3-62jf](https://github.com/coregx/gxpdf/security/advisories/GHSA-8g65-h4j3-62jf) (High, CVSS 7.5, affected `< 0.9.9`): the panic above is reachable from any PDF opened with `Open` or `OpenFromBytes`, and a caller that does not wrap the call in `recover()` loses the process.

## [0.9.8] - 2026-10-22

### Fixed
- **Text inside Form XObjects ignored nested transformation matrices** (#89). Text that Quartz and similar generators draw in a Form, one glyph at a time with a unit-sized font and a `cm` that sets its size and position, now combines the page `cm`, the Form `/Matrix` and nested glyph transforms, so extracted positions and sizes match what viewers draw. Form graphics state no longer leaks into the page, embedded font widths are used when character codes map directly to CIDs, and composite-font `/W` ranges are stored as ranges, so a PDF declaring a huge range no longer allocates a width per CID.
- **`TJ` adjustments ignored horizontal scaling** (#89). Numeric `TJ` adjustments now scale with the active `Tz` value, in page and Form text alike.
- **Stream tables dropped a closely spaced rightmost column** (#94). When the last column sat closer to its neighbour than the minimum column spacing, Stream extraction merged it away, so `2024`, `1450` and `(570)` were missing from the fixture table in #94. A right edge that repeats in the same position on at least two of the table's rows is now kept as a column; a single, unaligned or distant edge is still ignored.
- **Pages whose streams used more than one filter, or a filter other than Flate, could not be read** (#95). Text, fonts and object streams applied only the first filter of a stream, and most places supported only `/FlateDecode`, so content stored as `[/ASCII85Decode /FlateDecode]`, `/LZWDecode` or `/RunLengthDecode` failed or came out empty. All streams now go through one decoder that applies the whole filter chain (Flate, LZW, ASCII85, ASCIIHex and RunLength, with PNG and TIFF predictors), also when the filters or their parameters are indirect objects. Each decoding step is limited to 64 MiB of output, so a small stream cannot expand into gigabytes. A filter that cannot be decoded (JBIG2, CCITT fax, JPEG 2000, a crypt filter other than `Identity`, or an unknown name) is now an error instead of passing compressed bytes on as page content.
- **`GetImages` returned no PNG or JPEG images**, including those written by `creator`: since v0.1.0 the image filter name was compared with and without its leading slash, so no Flate or JPEG image was ever returned. Images are now decoded through the stream filter decoder, and a PNG or JPEG drawn with `creator` comes back from `GetImagesWithError` with its size, color space and data. An image may decode to the size its dictionary declares, up to 256 MiB; an image over that limit makes `GetImagesWithError` return an error instead of being left out.

### Changed
- **Text coordinates now include the page and Form transforms at every font size** (#96). Only Form text drawn with a font size of 2 or less was transformed; direct page text and larger Form text kept text-space coordinates, so the same text came out at different positions depending on how the PDF drew it. `TextElement` now reports the box the text covers on the page and its rendered height, for all text. This changes the reported coordinates of direct page text and of Form text larger than 2 units. `/Rotate` is still display metadata and is not applied.

## [0.9.7] - 2026-10-17

### Fixed
- **Non-ASCII text in Standard 14 fonts came out garbled**: text was written to the content stream as UTF-8 bytes, so "06:00 – 18:00" showed as "06:00 â€“ 18:00" in viewers and in extracted text. Text is now written in WinAnsiEncoding, which the font dictionaries already declare: Latin-1 letters (é ü ß Ø), € – — „ “ ” … • ™ Š Ž Œ and the rest of the encoding. Characters outside it (Cyrillic, Greek, CJK, Ł) are drawn and measured as `?`; they need an embedded TrueType font.
- **Watermark text had no font**: the font resource of a `TextWatermark` pointed to object 0, so viewers drew it in a substitute font, without the font's encoding.
- **Builder images were never embedded** (#101). `Container.Image` drew a grey rectangle in place of the image, sized it with a guessed 2:1 aspect ratio, and `Build()` returned no error. The image is now embedded (JPEG as it is, PNG with its transparency mask) in headers, footers, rows, columns and table cells. `FitWidth` and `FitHeight` keep the image's aspect ratio; with both, the image fits inside that box. Without options an image takes its pixel size (1 pixel = 1 point), never wider than the available width; an image taller than a page is scaled down to the page. Bytes that are not a JPEG or PNG make `Build()` return an error.
- **An image drawn several times was stored several times**: every placement wrote its own copy of the image data, so a logo in the header of a 50-page document was embedded 50 times. Each distinct image is now written once and shared by all placements (creator `Page.DrawImage` and builder).
- **Grayscale and CMYK JPEGs were declared RGB, and some PNGs lost their transparency** (creator and builder). A JPEG's color space now follows its component count: grayscale JPEGs are `DeviceGray` (viewers showed garbage or an error for the one-component stream), CMYK JPEGs are `DeviceCMYK`, with the inverted samples of Adobe/Photoshop CMYK files mapped back by a `/Decode` array. Paletted PNGs with a transparent color (typical logos) and 16-bit PNGs with alpha now keep their transparency, and semi-transparent pixels keep their color — it was premultiplied by alpha and came out darker. 16-bit grayscale PNGs are written as `DeviceGray`. A JPEG with an unsupported number of components, or whose header declares a zero width or height, is an error.
- **CJK line breaking in builder text**: a word containing CJK characters always started a new line, even when it fit on the current one. CJK text now continues the line and wraps between characters, without starting a line with closing punctuation (、。」）！？) or ending one with opening punctuation (「（). Rich text wraps CJK text too (it used to run past the line), CJK cells no longer make `Auto` table columns as wide as their whole text, and text continued on the next page no longer gains a space at each CJK line break.

### Security
- **Out-of-memory crash on a PDF with a huge `/Length`** (#92, by @chiliec). A stream's `/Length` sized the read buffer directly, so a few-hundred-byte PDF declaring `/Length 9000000000` made opening it or reading a page try to allocate ~9 GB and crash the process. Content streams and both XRef stream paths now read only the bytes actually present and report the length mismatch as an error.

## [0.9.6] - 2026-10-16

### Fixed
- **Row-spanning table cells** (#100). A `RowSpan` cell was laid out in its first row only: border and background stopped there, text was clipped, vertical alignment centered in the first row, and the rows did not grow to fit it. It now covers all spanned rows; rows that must grow do so in proportion to their height.
- **Row spans across page breaks** (#100). Cells after a break inside a span shifted left into the spanned column, and the spanning cell was lost. The cell now continues in its columns on the next page with its remaining content.
- **Table columns changed between pages**: a table continued on the next page re-resolved `Auto` column widths and, without `Columns`, the column count from the remaining rows (an `Auto` column went from 114pt to 6pt). The column grid is now kept for the whole table.
- **Content running off the page**: a table whose first row did not fit at the top of a page was drawn whole on one page below its bottom edge; a box whose first line did not fit near the bottom of a page was drawn below the page instead of moving to the next one.
- **Pagination never ended** for a table whose header was taller than the page.
- **Fonts that failed to load were ignored** (#102). `builder.WithFont` and `WithFontFile` dropped every error, so `Build()` succeeded and the text came out in Helvetica. `Build()` now returns an error per font, naming the family and the cause (`font "Missing": load TTF: open …`). Empty font data is an error too. `WithFont` loads from memory instead of a temporary file.
- **Text was measured and drawn with different fonts** for some family names: layout matched "times…"/"courier…" by prefix and ignoring case, the renderer matched exact names, so e.g. "courier" was measured as Courier and drawn in Helvetica. Both now resolve families through one resolver. Underline and strikethrough also used Standard 14 widths for registered fonts.
- **`PageNumber` in a page header or footer showed 1 on every page** ("Page 1 of 6" on all six pages). Header and footer blocks are shared by all pages, and the first page resolved them for every page.
- **An image in a row-spanning cell could be dropped by rounding**: grown rows can sum to a few ulps less than the image needs. Text allowed 0.01pt; images, spacers, `EnsureSpace` and table row fitting compared exactly. All fit decisions now use one tolerance.

### Added
- `builder.CellAllowBreak()` / `layout.TableCell.AllowBreak` — allow a page break inside a row span (dense tables).
- `builder.CellRepeatOnBreak()` / `layout.TableCell.RepeatOnBreak` — repeat a spanning cell's content on every page its span continues on, like a group header.
- `layout.Area.AtTop`, `layout.Fits`, `layout.FitTolerance` for `Element` implementations.
- `creator.LoadFontFromBytes` — load a TrueType/OpenType font from memory.
- `builder.WithFontFallback(family)` — draw text in an unknown family with this family instead of failing `Build()`.
- `examples/table-rowspan` — duty roster with row spans across pages.

### Changed
- **Rows linked by a row span stay on one page**: a group that does not fit in the rest of a page moves to the next page whole; a group taller than a page is broken.
- Custom layout drivers (not the built-in `Paginator`) must set `Area.AtTop` at the top of each page: elements return `Nothing` instead of forcing themselves when it is false.
- **An unknown font family is an error** (#102): text in a family that is neither registered nor a Standard 14 family used to be drawn in Helvetica silently; `Build()` now returns an error naming the family (with a hint when only the letter case differs from a registered name). Standard 14 families need no registration and match in any case, with the aliases Arial, Times New Roman and Courier New. To keep the old behavior, use `WithFontFallback("Helvetica")`.
- `gxpdf.Version` reports the module version recorded by the Go toolchain instead of a stale constant (`"0.1.0-alpha"`): the release tag when used as a dependency, a pseudo-version for builds from a checkout, `(devel)` for `go run`/`go test`. It is now a variable of type `string`.
- `gxpdf version` falls back to the toolchain's version, commit and modified state when release ldflags are absent (`go install`, local builds); release and `go install` builds print the same `vX.Y.Z`.
- **Minimum Go version is 1.26** (was 1.25, which is no longer supported by the Go team): required by the current `golang.org/x/crypto`, `x/net` and `x/text`. CI tests the two supported releases (`oldstable`, `stable`).
- deps: golang.org/x/crypto v0.53.0 → v0.58.0, golang.org/x/net v0.56.0 → v0.61.0, golang.org/x/text v0.38.0 → v0.43.0 (fix 10 advisories govulncheck reported in these modules; none was reachable from GxPDF), mscfb v1.0.7 → v1.0.9, pflag v1.0.9 → v1.0.10, efp v0.0.1 → v0.0.2.

---

## [0.9.5] - 2026-10-16

### Security
- **Crafted PDFs can no longer crash or hang the reader** (#103). Fixed unrecoverable crashes (`fatal error: stack overflow`, out of memory) and unbounded loops caused by: a cyclic page tree, a cyclic form field hierarchy, self-invoking or exponentially nested Form XObjects, and an inflated page tree `/Count`.
- **Malformed embedded TrueType fonts no longer panic** — table offset/length overflow in the TTF parser (#93, @chiliec).

### Fixed
- **`GetFormFields` crashed on ordinary radio-button groups** when called twice: reference resolution mutated cached objects (#103).
- **`PageCount` reports the pages actually present** instead of the page tree's `/Count` (#103).

### Added
- `ErrResourceLimitExceeded` — returned when a page exceeds a processing limit (100,000 Form XObject invocations).

### Changed
- Pages are indexed once; parsed Form XObject content is cached per page (2,000 invocations of one Form: 115–184 ms → 15–18 ms).
- deps: testify v1.11.1 → v1.12.1, excelize v2.10.0 → v2.11.0.

---

## [0.9.4] - 2026-08-02

### Fixed
- **VENUE column extraction restored** — v0.9.3 fix for column separation (#86) inadvertently removed all bounds expansion, causing VENUE column to always be empty; now expands only into explicitly covered cells while keeping columns separate

---

## [0.9.3] - 2026-08-02

### Fixed
- **Column content no longer merges with adjacent colspan cells** — header text ("TIME", "VENUE") was incorrectly pulled into neighboring columns when adjacent cells had rowspan/colspan; now each column contains only its own content (#86, @AtifChy)

---

## [0.9.2] - 2026-08-02

### Fixed
- **Lattice table extraction quality** — sections accuracy improved from 85.9% to 97.7% on 311-course exam schedule PDF, verified against DeepSeek ground truth with user-provided screenshots (#79)
  - Two-pass extraction: non-merged cells first (courses/sections), merged cells second (TIME/VENUE)
  - Coordinate space normalization between text and graphics elements
  - Mixed cell splitting: title+sections in one cell correctly separated
  - Venue contamination cleanup: removes leaked VENUE text from SECTIONS column
  - Grid edge extension captures text at table boundaries
  - Stateful CellExtractor prevents text bleeding between adjacent cells

### Added
- **Intersection-based grid construction** (ADR-005) — `BuildGridFromIntersections` uses ruling line intersection points for per-column cell boundaries (tabula-java 4-corner approach). Benefits PDFs with partial ruling lines.
- **Golden snapshot tests** — cell-level JSON snapshots for regression detection
- **Ground truth tests** — 311-course DeepSeek reference with quality thresholds
- **`Table.CellAt()` public API** — returns `*CellInfo` with `RowSpan`/`ColSpan` metadata

---

## [0.9.1] - 2026-07-31

### Fixed
- **Lattice table extraction quality** — 100% course extraction accuracy on 8-page exam schedule PDF (311/311 courses, verified against DeepSeek ground truth)
  - Per-row V-line detection prevents false column merges in multi-slot tables
  - `CoordinateNormalizer` aligns text and graphics coordinate spaces via hit-count detection
  - Grid edge extension (2×avgH) captures text beyond last ruling line
  - Merged cell bounds expansion extracts text from entire merged area
  - Outlier row height detection prevents false colSpan in header/footer rows
  - Stateful `CellExtractor` prevents text bleeding between adjacent grid cells

### Added
- **Golden snapshot tests** — cell-level JSON snapshots for regression detection (`go test -run TestGolden -update-golden` to regenerate)
- **Ground truth tests** — 311-course DeepSeek reference validates extraction quality with 80% thresholds for course titles, sections, and counts

---

## [0.9.0] - 2026-07-31

### Added
- **Merged cell detection for Lattice tables** — cells that visually span multiple rows or columns in grid-based PDFs (exam schedules, timetables, financial reports) are now correctly detected and reported with `RowSpan`/`ColSpan` values instead of appearing as multiple empty cells (#79)
  - New `DetectMergedCells()` function implements the Grid Gap Analysis algorithm: scans for absent interior ruling lines within each column/row range
  - `HLineIndex` / `VLineIndex` spatial indexes for O(1) line lookup during analysis
  - 70% minimum coverage ratio threshold for partial ruling lines (handles PDFs where borders don't span the full cell width)
  - `TableRegion.RulingLines` field stores ruling lines from detection phase for use in extraction
  - Owner cells receive correct `RowSpan`/`ColSpan`; covered cells remain as empty placeholders (backward compatible)
  - `Cell.IsMerged()` correctly returns `true` for spanning cells
- **`CellAt()` public API** — new `Table.CellAt(row, col)` method returns `*CellInfo` with `Text`, `Row`, `Col`, `RowSpan`, `ColSpan` fields and `IsMerged()` method; enables programmatic detection of merged cells in extracted tables
  - Existing `Cell(row, col)` method remains unchanged (returns plain text string)

---

## [0.8.5] - 2026-07-31

### Fixed
- **Lattice table detection for filled rectangles** — PDFs that draw table borders as filled rectangles (`re f` operator, common in wkhtmltopdf, Chrome print, and LibreOffice) now correctly produce Lattice mode results; previously only stroked lines (`S`) were recognized as ruling lines (#79, @AtifChy)
  - `GraphicsParser.fillPath()` creates `GraphicsTypeRectangle` elements from filled paths; previously `f`, `F`, `f*`, `B`, `B*`, `b`, `b*` operators discarded the path
  - `GraphicsParser` CTM tracking (`cm`, `q`, `Q` operators) — rectangle coordinates are now correctly transformed to page space
  - Y-coordinate normalization aligns graphics and text coordinate spaces (handles top-left-origin CTM pattern)
  - `DefaultRulingLineDetector.DetectRulingLines()` decomposes rectangles into ruling lines: thin rectangles (≤ 5pt) become a single line at midpoint; large rectangles become 4 edge lines
  - Lattice row order corrected: tables now output rows top-to-bottom (natural reading order)

---

## [0.8.4] - 2026-07-31

### Fixed
- **Lattice table extraction** — `MethodLattice` now correctly extracts ruling lines from PDF graphics for grid-based table detection; previously `graphicsElements` was always nil, causing silent fallback to Stream method (#79, @AtifChy)

---

## [0.8.3] - 2026-07-22

### Fixed
- **Unicode metadata encoding** — `SetTitle()`, `SetAuthor()`, `SetMetadata()` and Builder equivalents now correctly encode non-Latin text (Cyrillic, CJK, Arabic, Greek, emoji) as UTF-16BE hex strings with BOM per PDF spec §7.9.2.4 (#77)
  - Previously, non-ASCII characters in Info dictionary, annotations, form fields, and signature metadata rendered as mojibake in all PDF viewers
  - New `EncodeTextString()` in `internal/writer` auto-detects: ASCII → literal `(text)`, non-ASCII → `<FEFF...>` hex
  - Full surrogate pair support for emoji and supplementary Unicode planes (U+10000+)
  - All 15 text string call sites migrated: Info dict (5), annotations (6), form fields (4), signature dict (3) — removed 2 duplicate `escapePDFString()` functions

---

## [0.8.2] - 2026-05-21

### Fixed
- **Per-glyph text merging** — PDFs generated by wkhtmltopdf that emit one `Tj` operator per glyph now produce correctly merged words instead of `"D O M I C I L I O"` (#74)
  - New `mergeAdjacentElements()` collapses consecutive single-glyph TextElements sharing font/size/line into word-level elements
  - New `AssembleText()` replaces naive concatenation with spatial gap detection for word and line boundaries
- **Form XObject text extraction** — PDFs generated by TCPDF that place all page content inside Form XObjects (`Do` operator) now extract text correctly instead of returning empty strings (#74)
  - New `processFormXObject()` with resource stack push/pop and 8-level recursion guard
  - Handles nested XObjects and mixed direct/XObject content on the same page

### Added
- **Test fixtures** — Real-world CID TrueType shipping label PDFs from @iv7dev added to `testdata/pdfs/cid-fonts/` for regression testing

---

## [0.8.1] - 2026-05-21

### Fixed
- **CID TrueType text extraction** — `ExtractTextFromPage()` now correctly decodes CID TrueType fonts with Identity-H encoding and ToUnicode CMap (#74, @iv7dev)
  - Implemented `beginbfrange` array format parsing (previously silently skipped, producing empty CMap)
  - Fixed `use2ByteGlyphs` detection for Identity-H encoding in all `loadFontDecoder` fallback paths
  - Added `begincodespacerange` parsing to determine byte width from the PDF spec-defined signal
  - Added UTF-16BE surrogate pair decoding in CMap destinations (for supplementary Unicode planes)
  - Prevented `looksLikeGarbage` heuristic from downgrading composite (Type0) fonts to 1-byte mode

---

## [0.8.0] - 2026-05-07 "Extraction & Access"

### Added
- **Positioned Text Extraction** — `Page.ExtractTextElements()` and `Document.ExtractTextElementsFromPage()` return text runs with X, Y, Width, Height, FontName, FontSize (#68)
- **In-Memory PDF Opening** — `OpenFromBytes()`, `OpenFromBytesWithPassword()`, and context-aware variants for server-side workflows without temp file I/O (#68)
- **Embedded Font Extraction** — `Document.GetEmbeddedFonts()` and `GetEmbeddedFontsForPage()` extract TTF/OTF font binaries from parsed PDFs for round-trip preservation (#67)
- **LoadTTFFromBytes** — `fonts.LoadTTFFromBytes()` constructor for loading fonts from extracted binary data directly into Creator API
- **Vector Graphics Extraction** — `Document.GetVectorGraphics()` and `GetVectorGraphicsForPage()` extract paths, bezier curves, colors, and opacity from parsed PDFs (#66)
  - Path verb + coordinates model (MoveTo, LineTo, CubicTo, QuadTo, Close) compatible with gogpu/gg
  - Graphics state stack (`q`/`Q`), CTM tracking (`cm`), CMYK→RGB conversion
  - Stroke, fill, and fill-stroke paint modes with separate colors and opacity
  - Line cap, line join, miter limit extraction

### Fixed
- **uint16 overflow in FontSubset.MeasureString** — long strings no longer produce incorrect width calculations (#69, @yurikilian)

### Changed
- **Parser Reader Refactor** — Internal `Reader` refactored from `*os.File` to `io.ReadSeeker` interface, enabling in-memory PDF support
- **Test Coverage** — Project-wide coverage raised from 53.7% to 86.5%
  - 11,200+ lines of new enterprise-grade tests across 12 packages
  - All non-example packages now above 80% coverage threshold

---

## [0.7.0] - 2026-03-24 "Builder & Signatures"

### Added
- **Arc Drawing** - Elliptical and circular arcs with wedge/chord fill modes (#59)
  - `DrawArc(cx, cy, rx, ry, startAngle, sweepAngle, opts)` for elliptical arcs
  - `DrawCircularArc(cx, cy, radius, startAngle, sweepAngle, opts)` convenience wrapper
  - Wedge (pie-slice) fill: lines from arc endpoints to center
  - Chord fill: straight line between arc endpoints
  - Full styling support: stroke, fill, gradient, opacity, dash patterns
  - Arc-to-cubic-Bezier approximation (1 segment per 90°, Goldapp/Riskus formula)
- **Declarative Builder API** - QuestPDF-inspired document builder with automatic pagination
  - `builder.NewBuilder()` with functional options (page size, margins, fonts, metadata, default style)
  - Default style options: `WithDefaultFontSize()`, `WithDefaultFontFamily()`, `WithDefaultColor()`, `WithDefaultLineHeight()`
  - 12-column grid layout via `Row()`/`Col()` with automatic page breaks
  - Text styling via functional options: `Bold()`, `Italic()`, `FontSize()`, `TextColor()`, `BgColor()`, `AlignCenter()`, `AlignRight()`, `AlignJustify()`, `Underline()`, `Strikethrough()`, `LetterSpacing()`, `LineHeight()`
  - Page structure: `Header()`, `Content()`, `Footer()` with auto-repeating headers/footers
  - Content elements: `Text()`, `PageNumber()`, `Row()`, `Image()`, `Line()`, `Spacer()`
  - Page break control: `PageBreak()`, `KeepTogether()`, `EnsureSpace()`
  - Page numbers with two-pass placeholder resolution (`PageNum`, `TotalPages` constants)
  - 13 predefined colors + `Hex()` parser + `RGB()` / `RGB255()` constructors
  - Unit system: `Mm()`, `Cm()`, `In()`, `Pt()`, `Pct()`, `Fr()` — no `layout/` import needed
  - Per-page size and margin overrides via `page.Size()` / `page.Margins()`
  - Row options: `RowHeight()`, `RowBg()`, `RowPadding()` for height, background, and padding
  - Image options: `FitWidth()`, `FitHeight()` for constrained image sizing
  - Line options: `LineColor()`, `LineWidth()` for horizontal rules
  - Custom font registration: `WithFont()` (bytes) and `WithFontFile()` (path)
  - `Build()` → `[]byte`, `BuildTo(io.Writer)`, `BuildToFile(path)` output methods
  - Builder-owned types: `Value`, `Color`, `Size` — users import only `builder/`, never `layout/`
  - Predefined page sizes: `A4`, `A3`, `Letter`, `Legal`
  - Pure computation layout engine (`layout/`) with zero PDF dependencies
  - Font measurement bridge for Standard 14 + custom TTF fonts
  - Error accumulation: all errors returned on `Build()`, no silent failures
- **Enterprise Tables** - Full-featured table layout in Builder API
  - `Table()` with `Columns()`, `Header()`, `Row()`, `Footer()` builders
  - Column widths: `Auto` (content-driven), `Fixed`, `Pct`, `Fr` (proportional)
  - `ColSpan` and `RowSpan` for cell merging
  - Header repeat on overflow pages (automatic)
  - Page split between rows with header/footer preservation
  - Cell vertical alignment: `CellVAlignTop()`, `CellVAlignMiddle()`, `CellVAlignBottom()`
  - Cell styling: `CellPadding()`, `CellBg()`, `CellBorder()`, `CellTextColor()`
  - Row styling: `TableRowBg()` for zebra stripes and header backgrounds
  - Nested tables supported (any Element in cells)
- **Rich Text** - Multi-style inline text in Builder API
  - `RichText()` with `Span()` and `Link()` for mixed bold/italic/color within a paragraph
  - Baseline alignment for mixed font sizes
  - Justified text with proportional space distribution
  - URL link areas for hyperlink fragments
- **Digital Signatures** - Sign and verify PDFs (PAdES B-B and B-T)
  - `signature.SignDocument(pdfData, signer, opts...)` — sign any PDF
  - `signature.Verify(pdfData)` — extract and verify all signatures
  - `signature.NewLocalSigner(key, certs)` — RSA-SHA256 and ECDSA-SHA256
  - CMS/PKCS#7 SignedData with ESS signing-certificate-v2 (PAdES B-B conformance)
  - RFC 3161 timestamping via `WithTimestamp(tsaURL)` (PAdES B-T)
  - Incremental PDF update preserving existing content and signatures
  - ByteRange placeholder mechanism with SHA-256 hash
  - Zero external dependencies (Go stdlib only)
  - Options: `WithReason()`, `WithLocation()`, `WithContactInfo()`, `WithTimestamp()`
- **Text Measurement API** - Exported font metrics from `creator/`
  - `MeasureText()`, `FontAscender()`, `FontDescender()`, `FontCapHeight()`, `FontLineHeight()` for Standard 14 fonts
  - `CustomFont.Ascender()`, `.Descender()`, `.LineHeight()`, `.CapHeight()` for TTF fonts

### Fixed
- **Half-leading** - Text optically centered in line boxes (CSS half-leading model)
- **Pct double-resolution** - Column widths no longer double-applied in nested boxes

### Changed
- **CI**: Codecov action upgraded from v4 to v5 with OIDC authentication
- **README**: Added Codecov coverage badge

---

## [0.6.0] - 2026-02-25

### Added
- **Encrypted PDF Reading** - Open password-protected PDFs transparently (#34)
  - Standard Security Handler: RC4-40 (V=1/R=2), RC4-128 (V=2/R=3), AES-128 (V=4/R=4/AESV2)
  - `OpenWithPassword()` for PDFs with non-empty user passwords
  - `Open()` transparently handles empty-password encrypted PDFs (permissions-only)
  - Key derivation (Algorithm 2), password verification (Algorithm 6)
  - Per-object stream/string decryption before decompression
  - `ErrPasswordRequired` sentinel error for wrong/missing password
- **Full Gradient Rendering** - Linear and radial gradients now render as real color transitions (#57)
  - Replaces Phase 1 solid-color stub with full PDF Shading dictionaries
  - ShadingType 2 (axial) for linear gradients, ShadingType 3 (radial) for radial gradients
  - Multi-stop support via Type 3 stitching functions (Type 2 exponential for 2-stop)
  - Clip+Shade technique: path → `W n` (clip) → `/ShN sh` (shade within clip)
  - Works on all shape types: rectangles, circles, ellipses, polygons, Bezier curves
  - `/Extend [true true]` for color continuation beyond gradient bounds

### Fixed
- **ExtGState Object Creation** - Shape and text opacity now produce valid PDF output (#46, #47)
  - Root cause: ExtGState entries were registered in resource dictionary with placeholder object number `0`, but actual PDF indirect objects were never created — `/GS1 0 0 R` pointed to xref free entry
  - Fix adds STEP 3.6 in writer pipeline: `createExtGStateObjects()` materializes `<< /Type /ExtGState /ca {opacity} /CA {opacity} >>` dictionaries with real object numbers
  - Both page creation paths fixed: text-only (`createPageWithContent`) and graphics+text (`createPageWithAllContent`)

---

## [0.5.0] - 2026-02-23 "Opacity & Bezier"

### Added
- **Text Opacity** - New `AddTextColorAlpha`, `AddTextColorRotatedAlpha`, `AddTextCustomFontColorAlpha`, `AddTextCustomFontColorRotatedAlpha` methods (#46)
  - ExtGState transparency via `/ca` and `/CA` keys per ISO 32000 §11.6.4.4
  - Works with both standard 14 fonts and custom TTF/OTF fonts
  - Combines with rotation for watermark-style effects
- **Quadratic Bezier Curves** - `DrawQuadBezierCurve` with `QuadBezierSegment` struct (#45)
  - Exact degree elevation to cubic Bezier (not approximation)
  - `QuadBezierSegment.ToCubic()` for manual conversion
  - Multi-segment paths with full styling (stroke, fill, dash, opacity, gradient)

### Fixed
- **Shape Opacity** - `Opacity` on shape option structs now works correctly (#47)
  - Root cause: 3-layer pipeline gap — opacity accepted by creator but dropped during conversion
  - Fix propagates opacity through `convertOptions` → `writer.GraphicsOp` → ExtGState `gs` operator
  - Affects all shape types: circles, ellipses, rectangles, polygons, polylines, lines, Bezier curves

---

## [0.4.0] - 2026-02-21 "Creator API"

### Added
- **35+ Page Sizes** - Expanded from 8 to 38 built-in page sizes
  - ISO A series (A0–A8), ISO B series (B0–B6), ISO C/DL envelopes
  - ANSI engineering (C, D, E), photo sizes (4×6, 5×7, 8×10)
  - Book publishing (Digest, US Trade Book), JIS B series (B4, B5)
  - Presentation slides (16:9, 4:3) — PowerPoint/Keynote defaults
  - US #10 envelope, Executive, Half Letter
  - Map-based architecture replaces dual-switch for maintainability
- **Custom Page Dimensions** - `NewPageWithDimensions(widthPt, heightPt)` for arbitrary sizes (#41)
  - Unit conversion helpers: `InchesToPoints`, `MMToPoints`, `CMToPoints`
  - Reverse conversions: `PointsToInches`, `PointsToMM`, `PointsToCM`
- **Landscape Orientation** - `NewPageWithSize(size, Landscape)` parameter (#41)
  - Industry-standard swapped-MediaBox approach (no `/Rotate`)
  - `Portrait` / `Landscape` typed constants
- **Text Rotation** - `AddTextRotated` and `AddTextColorRotated` methods (#42)
  - Uses PDF `Tm` (text matrix) operator per ISO 32000 §9.4.2
  - Counter-clockwise rotation in degrees around origin point
  - Custom font variants: `AddTextCustomFontRotated`, `AddTextCustomFontColorRotated`

### Fixed
- **staticcheck QF1012** - Use `fmt.Fprintf` instead of `WriteString(Sprintf)` in font descriptors and table formatting

---

## [0.3.0] - 2026-02-16 "Parser Hardening"

### Added
- **Logging Package** - slog-based configurable logging (#21)
  - `logging.SetLogger()` / `logging.Logger()` API
  - Silent by default, opt-in via `slog.Handler`
  - All convenience methods (`ExtractText`, `ExtractTables`, `GetImages`) log errors via slog
- **Image XObject Rendering** - Complete image rendering in Writer (#36, #37)
  - `DrawImage()` and `DrawImageFit()` now produce visible images in PDFs
  - JPEG support via `/Filter /DCTDecode`
  - PNG support via `/Filter /FlateDecode` with `/SMask` for alpha channel
  - Proper CTM transformation for positioning and scaling
- **Watermark Rendering** - Writer now renders watermarks (#38)
  - Text watermarks with rotation, opacity, and font support
  - ExtGState for transparency
- **Text Extraction Example** - Added to README

### Fixed
- **Error Propagation** - Public API no longer silently swallows errors (#35, #39)
  - `ExtractTextFromPage()` now properly returns errors
  - Convenience methods log errors via slog instead of discarding them
  - `PageCount()`, `ExtractTables()`, `GetImages()` all log on failure
- **Parser Robustness** - 9 parser fixes from community contributions (#21-#33)
  - Leading whitespace before `%PDF-` header (#23)
  - CR line endings in `startxref` (#25)
  - Trailing garbage after `%%EOF` with progressive search (#27)
  - CMap `uint16` infinite loop — DoS vulnerability fix (#28)
  - Token position after indirect `Length` (#32)
  - Progressive xref stream buffer 1KB→4KB (#30)
  - `/W [0 0 0]` in xref streams (#31)
  - PNG predictor support for xref streams — all 5 filter types (#24)
  - Off-by-one xref object recovery with lenient parsing (#33)
- **Redundant `min()` helper** - Removed in favor of Go 1.21+ builtin (#29)

### Contributors
- [@mikeschinkel](https://github.com/mikeschinkel) — 11 PRs merged (parser hardening, logging)

---

## [0.2.1] - 2026-02-05

### Fixed
- **Hybrid-Reference PDF Support** - Fix `/Prev` chain and `/XRefStm` parsing (#19)
  - Follow `/Prev` links in trailer for incremental updates
  - Parse `/XRefStm` supplementary cross-reference streams
  - Cycle detection and depth limit for malformed PDFs
  - Fixes "object N not found in xref table" for MS Word-generated PDFs

---

## [0.2.0] - 2026-02-03 "Graphics Revolution"

### Added

#### Skia-like Graphics API (for GoGPU/gg integration)
- **Alpha Channel Support** - Transparency via ExtGState
  - `ColorRGBA` struct with alpha channel (0.0-1.0)
  - `Opacity` parameter on all drawing operations
  - ExtGState caching for efficient PDF output
  - 12 standard PDF blend modes
- **Push/Pop Graphics State** - Skia-like state stack
  - `Surface` type with state management
  - `PushTransform()`, `PushOpacity()`, `PushBlendMode()`
  - `Pop()` to restore previous state
  - `Transform` API: Translate, Scale, Rotate, Skew
- **Fill/Stroke Separation** - Independent fill and stroke
  - `Fill` struct: Paint, Opacity, FillRule (NonZero, EvenOdd)
  - `Stroke` struct: Paint, Width, LineCap, LineJoin, Dash
  - `SetFill()`, `SetStroke()` on Surface
  - LineCap: Butt, Round, Square
  - LineJoin: Miter, Round, Bevel
- **Paint Interface** - Unified color/gradient abstraction
  - `RGB()`, `RGBA()`, `Hex()`, `GrayN()` convenience functions
  - Color, ColorRGBA, ColorCMYK implement Paint
  - Ready for Gradient integration
- **Path Builder API** - Full vector path support
  - `NewPath()` with fluent API
  - `MoveTo()`, `LineTo()`, `CubicTo()`, `QuadraticTo()`, `Close()`
  - Shape helpers: `AddRect()`, `AddRoundedRect()`, `AddCircle()`, `AddEllipse()`, `AddArc()`
  - `DrawPath()`, `FillPath()`, `StrokePath()` on Surface
  - QuadraticTo automatically converts to cubic (PDF spec)

#### Forms API (Interactive PDF Forms)
- **Form Reading** - Read interactive form fields from PDFs
  - `Document.GetFormFields()` - Get all form fields
  - `Document.GetFieldValue(name)` - Get specific field value
  - `Document.HasForm()` - Check if PDF has interactive form
  - `FormField` type with accessors: Name, Type, Value, Options, Flags
  - Support for Text, Button, Choice, Signature field types
- **Form Writing** - Fill form fields programmatically
  - `Appender.SetFieldValue(name, value)` - Set field value
  - `Appender.GetFieldValue(name)` - Get current/pending value
  - Type validation (string for text, bool/string for checkboxes)
  - Option validation for choice fields
- **Form Flattening** - Convert forms to static content
  - `Appender.FlattenForm()` - Flatten all fields
  - `Appender.FlattenFields(names...)` - Flatten specific fields
  - `Appender.CanFlattenForm()` - Check if flattening is possible
- **WASM/Byte API** - Generate PDFs in memory
  - `Creator.WriteTo(io.Writer)` - Write to any writer
  - `Creator.Bytes()` - Get PDF as byte slice
  - `NewPdfWriterFromWriter(io.Writer)` - Low-level writer

#### Advanced Graphics
- **Linear Gradients** - Axial shading (ShadingType 2)
  - `NewLinearGradient(x1, y1, x2, y2)` constructor
  - `AddColorStop()` for color transitions
  - ExtendStart/ExtendEnd flags
- **Radial Gradients** - Radial shading (ShadingType 3)
  - `NewRadialGradient(x0, y0, r0, x1, y1, r1)` constructor
  - Focal point support (inner/outer circle)
- **ClipPath Support** - Clipping path operations
  - `PushClipPath()` with NonZero and EvenOdd fill rules
  - Convenience methods: `PushClipRect`, `PushClipCircle`, `PushClipEllipse`
  - PDF 1.7 Spec Section 8.5.4 compliant

---

## Planned (v0.7.0+)
- Digital signatures (sign and verify)
- PDF/A compliance

---

## [0.1.1] - 2026-01-30

### Added
- **Full Unicode Font Embedding** - Complete TrueType/OpenType infrastructure
  - Cyrillic, CJK (Chinese, Japanese, Korean), and special symbols support
  - TTF parser extensions: `post`, `OS/2`, `name` table parsing
  - FontDescriptor generator with all PDF metrics
  - ToUnicode CMap generation for text extraction
  - Font subsetting with deterministic naming (XXXXXX+FontName)
  - Type 0 Composite Font support for full Unicode range
- **Text Clipping** - Clip text to table cell boundaries
- **Enterprise Showcase** - Professional 7-page PDF brochure demonstrating all features

### Fixed
- **hhea Table Parsing** - Corrected numOfLongHorMetrics offset for proper glyph widths
- **Glyph Width Calculation** - Fixed empty GlyphWidths map issue
- **PostScriptName Parsing** - Fixed UTF-16BE decoding in `name` table (was causing garbled font names and rendering issues in PDF viewers)

### Planned
- Form filling (fill existing PDF forms)
- Form flattening (convert forms to static content)
- Digital signatures (sign and verify)
- PDF/A compliance (archival format)
- SVG import

---

## [0.1.0] - 2026-01-07

Initial public release of GxPDF - a modern, enterprise-grade PDF library for Go.

### Added

#### PDF Creation (Creator API)
- **Document Creation** - Create PDF documents from scratch
- **Text Rendering** - Add text with multiple fonts, sizes, and colors
- **Graphics** - Draw lines, rectangles, circles, polygons, ellipses, Bezier curves
- **Gradients** - Linear and radial gradient fills
- **Color Spaces** - RGB and CMYK color support
- **Tables** - Create tables with borders, backgrounds, and merged cells
- **Images** - Embed JPEG and PNG images with transparency support
- **Fonts** - Standard 14 PDF fonts + TTF/OTF font embedding
- **Chapters & TOC** - Document structure with auto-generated Table of Contents
- **Annotations** - Sticky notes, highlights, underlines, stamps
- **Interactive Forms (AcroForm)** - Text fields, checkboxes, radio buttons, dropdowns, list boxes
- **Encryption** - RC4 (40/128-bit) and AES (128/256-bit) encryption
- **Watermarks** - Text watermarks with rotation, opacity, and positioning
- **Bookmarks** - PDF outline/navigation structure
- **Page Operations** - Merge, split, rotate, append pages

#### PDF Reading & Extraction
- **PDF Parser** - Read PDF 1.0-2.0 files
  - Cross-reference table parsing (traditional and stream-based)
  - Object and stream parsing with caching
  - Indirect reference resolution
- **Text Extraction** - Extract text with X,Y positions
  - Unicode support (including Cyrillic)
  - Font decoding (CMap, Identity-H)
  - Content stream parsing
- **Table Extraction** - Industry-leading accuracy
  - 4-Pass Hybrid Detection Algorithm
  - Lattice mode (ruling lines) + Stream mode (whitespace analysis)
  - Multi-line cell support
  - 100% accuracy on real-world bank statements
- **Image Extraction** - Extract embedded images
- **Export Formats** - CSV, JSON, Excel

#### Infrastructure
- **Stream Decoders** - FlateDecode, ASCII85Decode, ASCIIHexDecode
- **Thread Safety** - Object cache with sync.RWMutex
- **DDD Architecture** - Domain-Driven Design with Rich Domain Model

### Architecture
- **Domain Layer** - Pure business logic with no external dependencies
- **Application Layer** - Use cases and service orchestration
- **Infrastructure Layer** - PDF parsing, encoding, file I/O
- **Public API** - Clean, intuitive API with functional options pattern

### Testing
- Comprehensive unit tests
- Integration tests with real PDF files
- Race detector clean
- golangci-lint with 15+ linters: 0 issues

### Documentation
- Full API documentation (godoc)
- Code examples for all features
- Architecture documentation
- Contributing guidelines
- Security policy

---

## Project Information

**Repository**: https://github.com/coregx/gxpdf

**License**: MIT

**Go Version**: 1.25+

---

[0.6.0]: https://github.com/coregx/gxpdf/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/coregx/gxpdf/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/coregx/gxpdf/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/coregx/gxpdf/compare/v0.2.1...v0.3.0
[0.2.1]: https://github.com/coregx/gxpdf/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/coregx/gxpdf/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/coregx/gxpdf/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/coregx/gxpdf/releases/tag/v0.1.0
