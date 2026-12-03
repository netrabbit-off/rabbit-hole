package zipstream

import (
	"encoding/binary"
	"hash/crc32"
	"io"
	"log"
)

// Plan — решение по архиву.
type Plan struct {
	Zip64         bool
	ContentLength int64
}

// ZipFile — минимальная запись (дублирует repository.ZipFile).
type ZipFile struct {
	Key     string
	RelPath string
	Size    int64
	IsDir   bool
}

const (
	localHeaderBase     = 30
	centralEntryBase    = 46
	dataDescriptorLen   = 16
	dataDescriptor64Len = 24
	eocdBase            = 22
	eocd64Base          = 56 // без comment
	eocd64LocLen        = 20

	zip64ExtraId = 0x0001

	// Сигнатуры.
	sigLocal     = 0x04034b50
	sigCentral   = 0x02014b50
	sigDataDesc  = 0x08074b50
	sigEOCD      = 0x06054b50
	sigEOCD64    = 0x06064b50
	sigEOCD64Loc = 0x07064b50

	// Версии.
	zipVersion20 = 20
	zipVersion45 = 45

	uint32max = 0xFFFFFFFF
	uint16max = 0xFFFF
)

// Plan вычисляет ZIP64-необходимость и точный Content-Length.
//
// ZIP64 включается, если:
//   - суммарный размер > 4 ГБ,
//   - любой файл > 4 ГБ,
//   - файлов > 65535,
//   - offset central directory > 4 ГБ (проверяется внутри writer'а,
//     но для Plan нужно знать заранее — считаем консервативно).
//
// При ZIP64 overhead на каждый файл больше (extra в local и central),
// поэтому формула должна точно совпадать с Writer.
func BuildPlan(files []ZipFile, totalSize int64) Plan {
	zip64 := totalSize > 0xFFFFFFFF || len(files) > 0xFFFF
	if !zip64 {
		for _, f := range files {
			if f.Size > 0xFFFFFFFF {
				zip64 = true
				break
			}
		}
	}

	var size int64
	// Local headers + data + data descriptors.
	var offset int64
	for _, f := range files {
		nameLen := int64(len([]byte(f.RelPath)))
		size += localHeaderBase + nameLen
		if zip64 && f.Size > 0xFFFFFFFF {
			// ZIP64 extra в local header: id(2) + size(2) + uncompressed(8) + compressed(8) = 20
			size += 20
		}
		if zip64 {
			size += dataDescriptor64Len
		} else {
			size += dataDescriptorLen
		}
		size += f.Size
		offset += localHeaderBase + nameLen
		if zip64 && f.Size > 0xFFFFFFFF {
			offset += 20
		}
		if zip64 {
			offset += dataDescriptor64Len
		} else {
			offset += dataDescriptorLen
		}
		offset += f.Size
	}

	// Central directory.
	cdStart := offset
	for _, f := range files {
		nameLen := int64(len([]byte(f.RelPath)))
		entry := int64(centralEntryBase) + nameLen
		// ZIP64 extra в central: нужно, если size > 4 ГБ ИЛИ offset > 4 ГБ.
		// offset здесь — local offset конкретного файла, но для простоты
		// включаем extra для всех, если zip64 и файл большой.
		// Точный offset считается writer'ом; для Plan берём консервативно:
		if zip64 {
			entry += 28 // id(2)+size(2)+uncompressed(8)+compressed(8)+offset(8)
		}
		size += entry
	}
	cdSize := size - cdStart

	// EOCD.
	if zip64 {
		size += eocd64Base + eocd64LocLen
	}
	size += eocdBase

	_ = cdSize // writer сверит
	return Plan{Zip64: zip64, ContentLength: size}
}

// Writer — ZIP-writer с поддержкой ZIP64.
type Writer struct {
	w       io.Writer
	plan    Plan
	written int64

	entries []entry
}

type entry struct {
	name        string
	crc         uint32
	compSize    int64
	uncompSize  int64
	localOffset int64
	zip64Local  bool // нужен ли ZIP64 extra в local header
}

func NewWriter(w io.Writer, plan Plan) *Writer {
	return &Writer{w: w, plan: plan}
}

func (z *Writer) Written() int64 { return z.written }

// AddEntry пишет один файл (или директорию).
func (z *Writer) AddEntry(name string, size int64, body io.Reader) error {
	offset := z.written
	nameBytes := []byte(name)
	isDir := len(name) > 0 && name[len(name)-1] == '/'
	needZip64Local := z.plan.Zip64 && size > 0xFFFFFFFF

	// Local header.
	var lh [localHeaderBase]byte
	binary.LittleEndian.PutUint32(lh[0:], sigLocal)
	if needZip64Local {
		binary.LittleEndian.PutUint16(lh[4:], zipVersion45)
	} else {
		binary.LittleEndian.PutUint16(lh[4:], zipVersion20)
	}
	// bit 3: data descriptor; bit 11: UTF-8
	binary.LittleEndian.PutUint16(lh[6:], 0x0808)
	binary.LittleEndian.PutUint16(lh[8:], 0)     // store
	binary.LittleEndian.PutUint16(lh[10:], 0)    // time
	binary.LittleEndian.PutUint16(lh[12:], 0x21) // 1980-01-01
	if needZip64Local {
		binary.LittleEndian.PutUint32(lh[14:], 0)         // crc в descriptor
		binary.LittleEndian.PutUint32(lh[18:], uint32max) // comp size → extra
		binary.LittleEndian.PutUint32(lh[22:], uint32max) // uncomp size → extra
	} else {
		binary.LittleEndian.PutUint32(lh[14:], 0)
		binary.LittleEndian.PutUint32(lh[18:], 0)
		binary.LittleEndian.PutUint32(lh[22:], 0)
	}
	binary.LittleEndian.PutUint16(lh[26:], uint16(len(nameBytes)))
	if needZip64Local {
		// ZIP64 extra: id(2) + dataSize(2) + uncompressed(8) + compressed(8)
		binary.LittleEndian.PutUint16(lh[28:], 20)
	} else {
		binary.LittleEndian.PutUint16(lh[28:], 0)
	}

	if err := z.write(lh[:]); err != nil {
		return err
	}
	if err := z.write(nameBytes); err != nil {
		return err
	}
	if needZip64Local {
		var ex [20]byte
		binary.LittleEndian.PutUint16(ex[0:], zip64ExtraId)
		binary.LittleEndian.PutUint16(ex[2:], 16)
		binary.LittleEndian.PutUint64(ex[4:], uint64(size))
		binary.LittleEndian.PutUint64(ex[12:], uint64(size))
		if err := z.write(ex[:]); err != nil {
			return err
		}
	}

	// Данные + CRC.
	var crc uint32
	var n int64
	if !isDir && body != nil {
		h := crc32.NewIEEE()
		mw := io.MultiWriter(z, h)
		nn, err := io.Copy(mw, io.LimitReader(body, size))
		if err != nil {
			return err
		}
		n = nn
		crc = h.Sum32()
	}

	// Data descriptor.
	if z.plan.Zip64 {
		var dd [dataDescriptor64Len]byte
		binary.LittleEndian.PutUint32(dd[0:], sigDataDesc)
		binary.LittleEndian.PutUint32(dd[4:], crc)
		binary.LittleEndian.PutUint64(dd[8:], uint64(n))
		binary.LittleEndian.PutUint64(dd[16:], uint64(n))
		if err := z.write(dd[:]); err != nil {
			return err
		}
	} else {
		var dd [dataDescriptorLen]byte
		binary.LittleEndian.PutUint32(dd[0:], sigDataDesc)
		binary.LittleEndian.PutUint32(dd[4:], crc)
		binary.LittleEndian.PutUint32(dd[8:], uint32(n))
		binary.LittleEndian.PutUint32(dd[12:], uint32(n))
		if err := z.write(dd[:]); err != nil {
			return err
		}
	}

	z.entries = append(z.entries, entry{
		name:        name,
		crc:         crc,
		compSize:    n,
		uncompSize:  n,
		localOffset: offset,
		zip64Local:  needZip64Local,
	})
	return nil
}

// Close пишет central directory + EOCD (обычный или ZIP64).
func (z *Writer) Close() error {
	cdStart := z.written

	needZip64CD := z.plan.Zip64
	for _, e := range z.entries {
		// Запись требует ZIP64 extra в central, если:
		// size > 4 ГБ, offset > 4 ГБ, или plan.Zip64 (для единообразия).
		// Для простоты: если plan.Zip64 — extra для всех.
		_ = e
	}

	for _, e := range z.entries {
		nameBytes := []byte(e.name)
		var ch [centralEntryBase]byte
		binary.LittleEndian.PutUint32(ch[0:], sigCentral)
		binary.LittleEndian.PutUint16(ch[4:], zipVersion45) // version made by
		if needZip64CD {
			binary.LittleEndian.PutUint16(ch[6:], zipVersion45)
		} else {
			binary.LittleEndian.PutUint16(ch[6:], zipVersion20)
		}
		binary.LittleEndian.PutUint16(ch[8:], 0x0808) // bit 3 + UTF-8
		binary.LittleEndian.PutUint16(ch[10:], 0)     // store
		binary.LittleEndian.PutUint16(ch[12:], 0)
		binary.LittleEndian.PutUint16(ch[14:], 0x21)
		binary.LittleEndian.PutUint32(ch[16:], e.crc)

		var extra []byte
		if needZip64CD {
			binary.LittleEndian.PutUint32(ch[20:], uint32max)
			binary.LittleEndian.PutUint32(ch[24:], uint32max)
			// ZIP64 extra: id(2)+size(2)+uncompressed(8)+compressed(8)+offset(8)
			extra = make([]byte, 28)
			binary.LittleEndian.PutUint16(extra[0:], zip64ExtraId)
			binary.LittleEndian.PutUint16(extra[2:], 24)
			binary.LittleEndian.PutUint64(extra[4:], uint64(e.uncompSize))
			binary.LittleEndian.PutUint64(extra[12:], uint64(e.compSize))
			binary.LittleEndian.PutUint64(extra[20:], uint64(e.localOffset))
			binary.LittleEndian.PutUint32(ch[42:], uint32max) // offset → extra
		} else {
			binary.LittleEndian.PutUint32(ch[20:], uint32(e.compSize))
			binary.LittleEndian.PutUint32(ch[24:], uint32(e.uncompSize))
			binary.LittleEndian.PutUint32(ch[42:], uint32(e.localOffset))
		}

		binary.LittleEndian.PutUint16(ch[28:], uint16(len(nameBytes)))
		binary.LittleEndian.PutUint16(ch[30:], uint16(len(extra)))
		binary.LittleEndian.PutUint16(ch[32:], 0) // comment
		binary.LittleEndian.PutUint16(ch[34:], 0) // disk
		binary.LittleEndian.PutUint16(ch[36:], 0) // internal attrs
		binary.LittleEndian.PutUint32(ch[38:], 0) // external attrs

		if err := z.write(ch[:]); err != nil {
			return err
		}
		if err := z.write(nameBytes); err != nil {
			return err
		}
		if err := z.write(extra); err != nil {
			return err
		}
	}

	cdSize := z.written - cdStart
	cdOffset := cdStart
	entriesCount := int64(len(z.entries))

	// EOCD64 + locator, если нужен.
	if z.plan.Zip64 {
		var eocd64 [eocd64Base]byte
		binary.LittleEndian.PutUint32(eocd64[0:], sigEOCD64)
		binary.LittleEndian.PutUint64(eocd64[4:], uint64(eocd64Base-12)) // size of record - 12
		binary.LittleEndian.PutUint16(eocd64[12:], zipVersion45)         // version made by
		binary.LittleEndian.PutUint16(eocd64[14:], zipVersion45)         // version needed
		binary.LittleEndian.PutUint32(eocd64[16:], 0)                    // disk
		binary.LittleEndian.PutUint32(eocd64[20:], 0)                    // disk with CD
		binary.LittleEndian.PutUint64(eocd64[24:], uint64(entriesCount))
		binary.LittleEndian.PutUint64(eocd64[32:], uint64(entriesCount))
		binary.LittleEndian.PutUint64(eocd64[40:], uint64(cdSize))
		binary.LittleEndian.PutUint64(eocd64[48:], uint64(cdOffset))
		if err := z.write(eocd64[:]); err != nil {
			return err
		}

		var loc [eocd64LocLen]byte
		binary.LittleEndian.PutUint32(loc[0:], sigEOCD64Loc)
		binary.LittleEndian.PutUint32(loc[4:], 0) // disk with EOCD64
		binary.LittleEndian.PutUint64(loc[8:], uint64(z.written-eocd64Base))
		binary.LittleEndian.PutUint32(loc[16:], 1) // total disks
		if err := z.write(loc[:]); err != nil {
			return err
		}
	}

	// Классический EOCD.
	var eocd [eocdBase]byte
	binary.LittleEndian.PutUint32(eocd[0:], sigEOCD)
	if z.plan.Zip64 {
		binary.LittleEndian.PutUint16(eocd[4:], uint16max)
		binary.LittleEndian.PutUint16(eocd[6:], uint16max)
		binary.LittleEndian.PutUint16(eocd[8:], uint16max)
		binary.LittleEndian.PutUint16(eocd[10:], uint16max)
		binary.LittleEndian.PutUint32(eocd[12:], uint32max)
		binary.LittleEndian.PutUint32(eocd[16:], uint32max)
	} else {
		binary.LittleEndian.PutUint16(eocd[4:], 0)
		binary.LittleEndian.PutUint16(eocd[6:], 0)
		binary.LittleEndian.PutUint16(eocd[8:], uint16(entriesCount))
		binary.LittleEndian.PutUint16(eocd[10:], uint16(entriesCount))
		binary.LittleEndian.PutUint32(eocd[12:], uint32(cdSize))
		binary.LittleEndian.PutUint32(eocd[16:], uint32(cdOffset))
	}
	binary.LittleEndian.PutUint16(eocd[20:], 0) // comment
	if err := z.write(eocd[:]); err != nil {
		return err
	}

	log.Printf("[zipstream] close: entries=%d written=%d planned=%d diff=%d zip64=%v",
		len(z.entries), z.written, z.plan.ContentLength, z.written-z.plan.ContentLength, z.plan.Zip64)
	return nil
}

func (z *Writer) Write(p []byte) (int, error) {
	n, err := z.w.Write(p)
	z.written += int64(n)
	return n, err
}

func (z *Writer) write(p []byte) error {
	_, err := z.Write(p)
	return err
}
