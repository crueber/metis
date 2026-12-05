package store

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
)

const (
	reverseDeltaMagic       = "METISRD2"
	reverseDeltaPageSize    = 4096
	reverseDeltaHeaderSize  = 84 // 8 magic + 4 page_size + 8 target_size + 32 base_sha256 + 32 target_sha256
	opCopyRun               = byte(0x01)
	opLiteral               = byte(0x02)
	maxDeltaChainDepth      = 256
	maxLiteralChunkSize     = 1 << 20 // 1 MiB
	maxHashBucketCandidates = 8
	maxDeltaPageSize        = 1 << 20 // 1 MiB safety bound for malformed headers
)

// CreateReverseDelta computes a shift-immune page-level reverse differential delta
// from baseDBPath (newer full snapshot) to targetDBPath (older snapshot), writing
// a gzip-compressed METISRD2 stream atomically to deltaOutPath.
func CreateReverseDelta(baseDBPath, targetDBPath, deltaOutPath string) (deltaSHA256 string, deltaSize int64, err error) {
	baseSHA, baseSize, err := hashFileRaw(baseDBPath)
	if err != nil {
		return "", 0, fmt.Errorf("hash base db: %w", err)
	}
	targetSHA, targetSize, err := hashFileRaw(targetDBPath)
	if err != nil {
		return "", 0, fmt.Errorf("hash target db: %w", err)
	}
	if baseSize < 0 || targetSize < 0 {
		return "", 0, errors.New("negative database file size")
	}
	baseFullPages := uint64(baseSize) / reverseDeltaPageSize
	if baseFullPages > math.MaxUint32 {
		return "", 0, fmt.Errorf("base database exceeds addressable page limit (%d pages)", baseFullPages)
	}

	// #nosec G304 -- caller passes verified backup artifact path
	baseFile, err := os.Open(baseDBPath)
	if err != nil {
		return "", 0, fmt.Errorf("open base db: %w", err)
	}
	defer baseFile.Close()

	// Index all full 4096-byte pages of baseDBPath by 16-byte SHA-256 prefix.
	// Capacity is capped at 65536 entries to bound allocation; baseFullPages is
	// only converted after the comparison proves it fits in an int.
	indexCapacity := 65536
	if baseFullPages < uint64(indexCapacity) {
		indexCapacity = int(baseFullPages) // baseFullPages < 65536
	}
	index := make(map[[16]byte][]uint32, indexCapacity)
	baseReader := bufio.NewReaderSize(baseFile, 256*1024)
	pageBuf := make([]byte, reverseDeltaPageSize)
	for pageIdx := uint64(0); pageIdx < baseFullPages; pageIdx++ {
		if _, rerr := io.ReadFull(baseReader, pageBuf); rerr != nil {
			return "", 0, fmt.Errorf("read base page %d: %w", pageIdx, rerr)
		}
		sum := sha256.Sum256(pageBuf)
		var key [16]byte
		copy(key[:], sum[:16])
		bucket := index[key]
		if len(bucket) < maxHashBucketCandidates {
			index[key] = append(bucket, uint32(pageIdx)) // #nosec G115 -- pageIdx < baseFullPages <= math.MaxUint32
		}
	}

	// #nosec G304 -- caller passes verified backup artifact path
	targetFile, err := os.Open(targetDBPath)
	if err != nil {
		return "", 0, fmt.Errorf("open target db: %w", err)
	}
	defer targetFile.Close()

	outDir := filepath.Dir(deltaOutPath)
	tmpFile, err := os.CreateTemp(outDir, ".metis-rdelta-*.tmp")
	if err != nil {
		return "", 0, fmt.Errorf("create temp delta file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if tmpFile != nil {
			_ = tmpFile.Close()
		}
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	bw := bufio.NewWriterSize(tmpFile, 64*1024)
	gz := gzip.NewWriter(bw)

	var hdr [reverseDeltaHeaderSize]byte
	copy(hdr[0:8], reverseDeltaMagic)
	binary.BigEndian.PutUint32(hdr[8:12], reverseDeltaPageSize)
	binary.BigEndian.PutUint64(hdr[12:20], uint64(targetSize))
	copy(hdr[20:52], baseSHA[:])
	copy(hdr[52:84], targetSHA[:])
	if _, err := gz.Write(hdr[:]); err != nil {
		return "", 0, fmt.Errorf("write delta header: %w", err)
	}

	var (
		copyActive    bool
		copyStartPage uint32
		copyPageCount uint32
		litBuf        bytes.Buffer
		recHdr        [9]byte
	)

	flushCopy := func() error {
		if !copyActive {
			return nil
		}
		recHdr[0] = opCopyRun
		binary.BigEndian.PutUint32(recHdr[1:5], copyStartPage)
		binary.BigEndian.PutUint32(recHdr[5:9], copyPageCount)
		if _, werr := gz.Write(recHdr[:9]); werr != nil {
			return werr
		}
		copyActive = false
		copyStartPage = 0
		copyPageCount = 0
		return nil
	}

	flushLiteral := func() error {
		if litBuf.Len() == 0 {
			return nil
		}
		litLen := litBuf.Len()
		if litLen > math.MaxUint32 {
			return errors.New("literal chunk exceeds uint32 length")
		}
		recHdr[0] = opLiteral
		binary.BigEndian.PutUint32(recHdr[1:5], uint32(litLen)) // #nosec G115 -- bounds checked above
		if _, werr := gz.Write(recHdr[:5]); werr != nil {
			return werr
		}
		if _, werr := gz.Write(litBuf.Bytes()); werr != nil {
			return werr
		}
		litBuf.Reset()
		return nil
	}

	targetReader := bufio.NewReaderSize(targetFile, 256*1024)
	candBuf := make([]byte, reverseDeltaPageSize)

	for {
		n, rerr := io.ReadFull(targetReader, pageBuf)
		if rerr == io.EOF {
			break
		}
		if rerr == io.ErrUnexpectedEOF {
			if err := flushCopy(); err != nil {
				return "", 0, fmt.Errorf("flush copy run before trailing literal: %w", err)
			}
			if litBuf.Len()+n > maxLiteralChunkSize {
				if err := flushLiteral(); err != nil {
					return "", 0, fmt.Errorf("flush literal before trailing bytes: %w", err)
				}
			}
			litBuf.Write(pageBuf[:n])
			break
		}
		if rerr != nil {
			return "", 0, fmt.Errorf("read target db: %w", rerr)
		}

		// 1. Extend open OP_COPY_RUN contiguously when base page (lastSrcPage + 1) matches.
		if copyActive {
			nextSrc := uint64(copyStartPage) + uint64(copyPageCount)
			if nextSrc < baseFullPages && copyPageCount < math.MaxUint32 {
				off := int64(nextSrc) * reverseDeltaPageSize
				if _, aerr := baseFile.ReadAt(candBuf, off); aerr == nil && bytes.Equal(pageBuf, candBuf) {
					copyPageCount++
					continue
				}
			}
		}

		// 2. Otherwise search indexed candidate pages and verify exact 4096-byte equality.
		sum := sha256.Sum256(pageBuf)
		var key [16]byte
		copy(key[:], sum[:16])

		matched := false
		var matchedPage uint32
		for _, candPage := range index[key] {
			off := int64(candPage) * reverseDeltaPageSize
			if _, aerr := baseFile.ReadAt(candBuf, off); aerr == nil && bytes.Equal(pageBuf, candBuf) {
				matched = true
				matchedPage = candPage
				break
			}
		}

		if matched {
			if err := flushLiteral(); err != nil {
				return "", 0, fmt.Errorf("flush literal run: %w", err)
			}
			if err := flushCopy(); err != nil {
				return "", 0, fmt.Errorf("flush prior copy run: %w", err)
			}
			copyActive = true
			copyStartPage = matchedPage
			copyPageCount = 1
			continue
		}

		// 3. Emit page into buffered OP_LITERAL.
		if err := flushCopy(); err != nil {
			return "", 0, fmt.Errorf("flush copy run: %w", err)
		}
		if litBuf.Len()+reverseDeltaPageSize > maxLiteralChunkSize {
			if err := flushLiteral(); err != nil {
				return "", 0, fmt.Errorf("flush literal chunk: %w", err)
			}
		}
		litBuf.Write(pageBuf)
	}

	if err := flushCopy(); err != nil {
		return "", 0, fmt.Errorf("flush final copy run: %w", err)
	}
	if err := flushLiteral(); err != nil {
		return "", 0, fmt.Errorf("flush final literal: %w", err)
	}
	if err := gz.Close(); err != nil {
		return "", 0, fmt.Errorf("close gzip delta stream: %w", err)
	}
	if err := bw.Flush(); err != nil {
		return "", 0, fmt.Errorf("flush delta buffer: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		return "", 0, fmt.Errorf("sync delta file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		tmpFile = nil
		return "", 0, fmt.Errorf("close delta file: %w", err)
	}
	tmpFile = nil

	if err := os.Chmod(tmpPath, 0600); err != nil {
		return "", 0, fmt.Errorf("chmod delta file: %w", err)
	}
	if err := os.Rename(tmpPath, deltaOutPath); err != nil {
		return "", 0, fmt.Errorf("commit delta file: %w", err)
	}
	cleanupTmp = false

	return hashFile(deltaOutPath)
}

// ApplyReverseDelta verifies baseDBPath against the METISRD2 header, replays copy and
// literal records into a temp file, verifies the resulting SHA-256 bit-for-bit against
// the header TargetSHA256, and atomically renames to targetOutPath.
func ApplyReverseDelta(baseDBPath, deltaPath, targetOutPath string) error {
	actualBaseSHA, baseSize, err := hashFileRaw(baseDBPath)
	if err != nil {
		return fmt.Errorf("hash base db: %w", err)
	}
	if baseSize < 0 {
		return errors.New("negative base db size")
	}

	// #nosec G304 -- caller passes verified backup artifact path
	baseFile, err := os.Open(baseDBPath)
	if err != nil {
		return fmt.Errorf("open base db: %w", err)
	}
	defer baseFile.Close()

	// #nosec G304 -- caller passes verified backup delta path
	deltaFile, err := os.Open(deltaPath)
	if err != nil {
		return fmt.Errorf("open delta file: %w", err)
	}
	defer deltaFile.Close()

	br := bufio.NewReaderSize(deltaFile, 64*1024)
	gz, err := gzip.NewReader(br)
	if err != nil {
		return fmt.Errorf("open gzip delta stream: %w", err)
	}
	defer gz.Close()
	gz.Multistream(false)

	var hdr [reverseDeltaHeaderSize]byte
	if _, err := io.ReadFull(gz, hdr[:]); err != nil {
		return fmt.Errorf("read delta header: %w", err)
	}
	if string(hdr[0:8]) != reverseDeltaMagic {
		return fmt.Errorf("invalid reverse delta magic %q", string(hdr[0:8]))
	}
	pageSize := binary.BigEndian.Uint32(hdr[8:12])
	if pageSize == 0 || pageSize > maxDeltaPageSize {
		return fmt.Errorf("invalid reverse delta page size %d", pageSize)
	}
	targetSize := binary.BigEndian.Uint64(hdr[12:20])
	baseSHA := hdr[20:52]
	targetSHA := hdr[52:84]

	if !bytes.Equal(actualBaseSHA[:], baseSHA) {
		return fmt.Errorf("reverse delta base sha256 mismatch: got %s, expected %s",
			hex.EncodeToString(actualBaseSHA[:]), hex.EncodeToString(baseSHA))
	}

	outDir := filepath.Dir(targetOutPath)
	tmpOut, err := os.CreateTemp(outDir, ".metis-apply-*.db")
	if err != nil {
		return fmt.Errorf("create temp target db: %w", err)
	}
	tmpPath := tmpOut.Name()
	cleanupTmp := true
	defer func() {
		if tmpOut != nil {
			_ = tmpOut.Close()
		}
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	bw := bufio.NewWriterSize(tmpOut, 64*1024)
	outHasher := sha256.New()
	mw := io.MultiWriter(bw, outHasher)
	copyBuf := make([]byte, 64*1024)

	var (
		written uint64
		opBuf   [1]byte
		arg8    [8]byte
		arg4    [4]byte
	)

	for {
		_, err := io.ReadFull(gz, opBuf[:])
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read reverse delta opcode: %w", err)
		}

		switch opBuf[0] {
		case opCopyRun:
			if _, err := io.ReadFull(gz, arg8[:]); err != nil {
				return fmt.Errorf("read copy run record: %w", err)
			}
			srcStartPage := binary.BigEndian.Uint32(arg8[0:4])
			pageCount := binary.BigEndian.Uint32(arg8[4:8])
			if pageCount == 0 {
				return errors.New("invalid copy run with zero page count")
			}
			offset := uint64(srcStartPage) * uint64(pageSize)
			length := uint64(pageCount) * uint64(pageSize)
			if offset > uint64(baseSize) || length > uint64(baseSize)-offset {
				return fmt.Errorf("copy run out of base bounds: offset=%d len=%d base_size=%d", offset, length, baseSize)
			}
			if length > targetSize-written {
				return fmt.Errorf("copy run exceeds target size: written=%d len=%d target_size=%d", written, length, targetSize)
			}
			if offset > math.MaxInt64 || length > math.MaxInt64 {
				return errors.New("copy run exceeds int64 offset bounds")
			}
			sr := io.NewSectionReader(baseFile, int64(offset), int64(length))
			n, cerr := io.CopyBuffer(mw, sr, copyBuf)
			if cerr != nil {
				return fmt.Errorf("replay copy run: %w", cerr)
			}
			if uint64(n) != length { // #nosec G115 -- n >= 0 from io.CopyBuffer
				return fmt.Errorf("short copy run replay: copied %d, want %d", n, length)
			}
			written += length

		case opLiteral:
			if _, err := io.ReadFull(gz, arg4[:]); err != nil {
				return fmt.Errorf("read literal record length: %w", err)
			}
			byteLen := binary.BigEndian.Uint32(arg4[0:4])
			if uint64(byteLen) > targetSize-written {
				return fmt.Errorf("literal record exceeds target size: written=%d len=%d target_size=%d", written, byteLen, targetSize)
			}
			n, cerr := io.CopyBuffer(mw, io.LimitReader(gz, int64(byteLen)), copyBuf)
			if cerr != nil {
				return fmt.Errorf("replay literal record: %w", cerr)
			}
			if n != int64(byteLen) {
				return fmt.Errorf("truncated literal record: got %d, want %d", n, byteLen)
			}
			written += uint64(byteLen)

		default:
			return fmt.Errorf("unknown reverse delta opcode 0x%02x", opBuf[0])
		}
	}

	if written != targetSize {
		return fmt.Errorf("reverse delta output size mismatch: got %d, expected %d", written, targetSize)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("verify gzip trailer: %w", err)
	}
	if _, err := br.ReadByte(); err != io.EOF {
		return errors.New("unexpected trailing data after reverse delta gzip stream")
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("flush target output: %w", err)
	}
	if err := tmpOut.Sync(); err != nil {
		return fmt.Errorf("sync target output: %w", err)
	}
	if err := tmpOut.Close(); err != nil {
		tmpOut = nil
		return fmt.Errorf("close target output: %w", err)
	}
	tmpOut = nil

	gotTargetSHA := outHasher.Sum(nil)
	if !bytes.Equal(gotTargetSHA, targetSHA) {
		return fmt.Errorf("reconstructed target sha256 mismatch: got %s, expected %s",
			hex.EncodeToString(gotTargetSHA), hex.EncodeToString(targetSHA))
	}

	if err := os.Chmod(tmpPath, 0600); err != nil {
		return fmt.Errorf("chmod reconstructed target db: %w", err)
	}
	if err := os.Rename(tmpPath, targetOutPath); err != nil {
		return fmt.Errorf("commit reconstructed target db: %w", err)
	}
	cleanupTmp = false
	return nil
}

// ReconstructSnapshot walks the reverse delta chain from targetManifest in backupDir
// back to an existing full .db base snapshot, pre-verifies all checksums in the chain,
// and applies the reverse deltas sequentially into outPath.
func ReconstructSnapshot(backupDir string, targetManifest BackupManifest, outPath string) error {
	if targetManifest.DeltaFile == "" {
		return errors.New("target manifest does not reference a reverse delta")
	}
	if !isSafeSnapshotFilename(targetManifest.DeltaFile) {
		return fmt.Errorf("unsafe delta_file %q", targetManifest.DeltaFile)
	}
	if !isSafeSnapshotFilename(targetManifest.DeltaBaseFile) {
		return fmt.Errorf("unsafe delta_base_file %q", targetManifest.DeltaBaseFile)
	}

	chain := []BackupManifest{targetManifest}
	seen := map[string]bool{
		targetManifest.DBFile: true,
	}

	var (
		baseDBPath   string
		baseManifest BackupManifest
	)

	cur := targetManifest
	for {
		if !isSafeSnapshotFilename(cur.DeltaBaseFile) {
			return fmt.Errorf("unsafe delta_base_file %q in chain", cur.DeltaBaseFile)
		}
		candidateBasePath := filepath.Join(backupDir, cur.DeltaBaseFile)
		nextManifest, err := loadAndValidateBackupManifest(candidateBasePath)
		if err != nil {
			return fmt.Errorf("load base manifest for %s: %w", cur.DeltaBaseFile, err)
		}
		if cur.DeltaBaseSHA256 != "" && nextManifest.SHA256 != cur.DeltaBaseSHA256 {
			return fmt.Errorf("delta base sha256 mismatch for %s: manifest has %s, expected %s",
				cur.DeltaBaseFile, nextManifest.SHA256, cur.DeltaBaseSHA256)
		}

		if info, statErr := os.Stat(candidateBasePath); statErr == nil && info.Mode().IsRegular() {
			baseDBPath = candidateBasePath
			baseManifest = nextManifest
			break
		}

		if nextManifest.DeltaFile == "" {
			return fmt.Errorf("missing base snapshot %s required to reconstruct %s", cur.DeltaBaseFile, targetManifest.DBFile)
		}
		if !isSafeSnapshotFilename(nextManifest.DeltaFile) {
			return fmt.Errorf("unsafe delta_file %q in chain", nextManifest.DeltaFile)
		}
		if seen[nextManifest.DBFile] {
			return fmt.Errorf("cycle detected in reverse delta chain at %s", nextManifest.DBFile)
		}
		if len(chain) >= maxDeltaChainDepth {
			return fmt.Errorf("reverse delta chain exceeds max depth %d", maxDeltaChainDepth)
		}
		seen[nextManifest.DBFile] = true
		chain = append(chain, nextManifest)
		cur = nextManifest
	}

	// Pre-flight verification of starting base .db and every .rdelta.gz in the chain.
	baseSum, baseSize, err := hashFile(baseDBPath)
	if err != nil {
		return fmt.Errorf("hash base snapshot %s: %w", baseManifest.DBFile, err)
	}
	if baseSum != baseManifest.SHA256 || baseSize != baseManifest.SizeBytes {
		return fmt.Errorf("base snapshot %s checksum/size mismatch: got %s (%d), expected %s (%d)",
			baseManifest.DBFile, baseSum, baseSize, baseManifest.SHA256, baseManifest.SizeBytes)
	}

	for _, m := range chain {
		deltaPath := filepath.Join(backupDir, m.DeltaFile)
		gotDeltaSum, gotDeltaSize, err := hashFile(deltaPath)
		if err != nil {
			return fmt.Errorf("verify delta %s: %w", m.DeltaFile, err)
		}
		if m.DeltaSHA256 != "" && gotDeltaSum != m.DeltaSHA256 {
			return fmt.Errorf("delta %s checksum mismatch: got %s, expected %s", m.DeltaFile, gotDeltaSum, m.DeltaSHA256)
		}
		if m.DeltaSizeBytes > 0 && gotDeltaSize != m.DeltaSizeBytes {
			return fmt.Errorf("delta %s size mismatch: got %d, expected %d", m.DeltaFile, gotDeltaSize, m.DeltaSizeBytes)
		}
	}

	outDir := filepath.Dir(outPath)
	var tempPaths []string
	defer func() {
		for _, p := range tempPaths {
			_ = os.Remove(p)
		}
	}()

	curBasePath := baseDBPath
	for i := len(chain) - 1; i >= 0; i-- {
		stepManifest := chain[i]
		deltaPath := filepath.Join(backupDir, stepManifest.DeltaFile)

		stepOutPath := outPath
		if i > 0 {
			tf, terr := os.CreateTemp(outDir, ".metis-reconstruct-*.db")
			if terr != nil {
				return fmt.Errorf("create intermediate reconstruct file: %w", terr)
			}
			stepOutPath = tf.Name()
			_ = tf.Close()
			tempPaths = append(tempPaths, stepOutPath)
		}

		if err := ApplyReverseDelta(curBasePath, deltaPath, stepOutPath); err != nil {
			return fmt.Errorf("apply reverse delta %s: %w", stepManifest.DeltaFile, err)
		}
		curBasePath = stepOutPath
	}

	gotOutSum, gotOutSize, err := hashFile(outPath)
	if err != nil {
		return fmt.Errorf("hash reconstructed snapshot: %w", err)
	}
	if gotOutSum != targetManifest.SHA256 || gotOutSize != targetManifest.SizeBytes {
		return fmt.Errorf("reconstructed snapshot verification mismatch: got %s (%d), expected %s (%d)",
			gotOutSum, gotOutSize, targetManifest.SHA256, targetManifest.SizeBytes)
	}
	return nil
}

func isSafeSnapshotFilename(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return false
	}
	return filepath.Base(name) == name
}

func hashFileRaw(path string) ([32]byte, int64, error) {
	var zero [32]byte
	// #nosec G304 -- caller passes a verified backup artifact path
	f, err := os.Open(path)
	if err != nil {
		return zero, 0, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return zero, 0, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return zero, 0, err
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out, info.Size(), nil
}
