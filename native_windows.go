//go:build windows

package main

// Прямое чтение SMART через DeviceIoControl — без smartctl и без внешних
// пакетов: syscall.CreateFile и syscall.DeviceIoControl есть в стандартной
// библиотеке, поэтому собирается Go 1.20 под Windows 7 и 32-bit.
//
// Буферы собираем как []byte с явными смещениями (а не Go-структурами):
// так мы точно контролируем раскладку и не зависим от выравнивания полей.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
)

const (
	// CTL_CODE(DeviceType, Function, Method, Access) =
	//   DeviceType<<16 | Access<<14 | Function<<2 | Method
	ioctlStorageQueryProperty = 0x002D1400 // (0x2D, 0x500, BUFFERED, ANY)
	ioctlDiskGetLengthInfo    = 0x0007405C // (0x07, 0x017, BUFFERED, READ)
	smartRcvDriveData         = 0x0007C088 // (0x07, 0x022, BUFFERED, READ|WRITE)

	// STORAGE_PROPERTY_ID
	storageDeviceProperty                  = 0
	storageAdapterProtocolSpecificProperty = 49
	storageDeviceProtocolSpecificProperty  = 50

	// ATA-команды и подкоманды SMART
	ataIdentify         = 0xEC
	ataSmart            = 0xB0
	smartReadData       = 0xD0
	smartReadThresholds = 0xD1

	maxPhysicalDrives = 32
)

// nativeScan перебирает \\.\PhysicalDrive0..31 и читает каждый.
func nativeScan() ([]nativeDrive, error) {
	var drives []nativeDrive
	denied := 0
	for i := 0; i < maxPhysicalDrives; i++ {
		h, err := openDrive(i)
		if err != nil {
			if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
				denied++
			}
			continue // диска с таким номером нет
		}
		r, err := readNative(h, i)
		syscall.CloseHandle(h)
		drives = append(drives, nativeDrive{Index: i, Report: r, Err: err})
	}
	if len(drives) == 0 && denied > 0 {
		return nil, errors.New("нет доступа к дискам — запустите от имени администратора")
	}
	return drives, nil
}

func openDrive(i int) (syscall.Handle, error) {
	path, err := syscall.UTF16PtrFromString(fmt.Sprintf(`\\.\PhysicalDrive%d`, i))
	if err != nil {
		return 0, err
	}
	// SMART_RCV_DRIVE_DATA требует READ|WRITE — поэтому и нужен администратор.
	// Писать на диск мы ничего не будем.
	return syscall.CreateFile(path,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
		nil, syscall.OPEN_EXISTING, 0, 0)
}

// ioctl — тонкая обёртка над DeviceIoControl для []byte.
func ioctl(h syscall.Handle, code uint32, in, out []byte) (uint32, error) {
	var inPtr *byte
	if len(in) > 0 {
		inPtr = &in[0]
	}
	var n uint32
	err := syscall.DeviceIoControl(h, code, inPtr, uint32(len(in)),
		&out[0], uint32(len(out)), &n, nil)
	return n, err
}

func readNative(h syscall.Handle, idx int) (*driveReport, error) {
	r := &driveReport{}
	r.Device.Name = fmt.Sprintf("PhysicalDrive%d", idx)

	// 1. Кто это: шина, модель, серийник. Работает для любых дисков.
	query := make([]byte, 12) // STORAGE_PROPERTY_QUERY{PropertyId=0, QueryType=Standard}
	binary.LittleEndian.PutUint32(query[0:], storageDeviceProperty)
	buf := make([]byte, 1024)
	n, err := ioctl(h, ioctlStorageQueryProperty, query, buf)
	if err != nil {
		return r, fmt.Errorf("StorageDeviceProperty: %w", err)
	}
	desc, err := parseDeviceDescriptor(buf[:n])
	if err != nil {
		return r, err
	}
	r.ModelName, r.SerialNumber, r.FirmwareVersion = desc.Product, desc.Serial, desc.Revision

	// 2. Объём.
	lb := make([]byte, 8)
	if _, err := ioctl(h, ioctlDiskGetLengthInfo, nil, lb); err == nil {
		r.UserCapacity.Bytes = int64(binary.LittleEndian.Uint64(lb))
	}

	// 3. SMART — путь зависит от шины.
	switch desc.BusType {
	case busTypeNvme:
		r.Device.Protocol = "NVMe"
		log, err := readNVMeHealth(h)
		if err != nil {
			return r, fmt.Errorf("NVMe health log не прочитан (нужна Windows 10+): %w", err)
		}
		r.NVMeLog = log
		r.Temperature.Current = log.Temperature
		r.PowerOnTime.Hours = log.PowerOnHours
	case busTypeUsb:
		return r, errors.New("USB-диск: SMART через переходник обычно недоступен")
	default: // ATA, SATA, иногда RAID/SCSI — пробуем как ATA
		r.Device.Protocol = "ATA"
		if err := readATA(h, r); err != nil {
			if desc.BusType == busTypeRAID {
				err = fmt.Errorf("контроллер в режиме RAID/RST: %w", err)
			}
			return r, err
		}
	}
	return r, nil
}

// ---------- SATA: SMART_RCV_DRIVE_DATA ----------

// smartCmd отправляет ATA-команду и возвращает 512 байт ответа.
//
// SENDCMDINPARAMS (pack 1), без последнего bBuffer[1] — 32 байта:
//
//	0 cBufferSize(4)
//	4 IDEREGS: Features, SectorCount, SectorNumber, CylLow, CylHigh, DriveHead, Command, Reserved
//	12 bDriveNumber  13 bReserved[3]  16 dwReserved[4]
//
// SENDCMDOUTPARAMS: 0 cBufferSize(4), 4 DRIVERSTATUS(12: bDriverError, bIDEError, ...), 16 данные.
func smartCmd(h syscall.Handle, features, command byte) ([]byte, error) {
	in := make([]byte, 32)
	binary.LittleEndian.PutUint32(in[0:], 512)
	in[4] = features
	in[5] = 1 // SectorCount
	in[6] = 1 // SectorNumber
	if command == ataSmart {
		in[7], in[8] = 0x4F, 0xC2 // "подпись" SMART в CylLow/CylHigh
	}
	in[9] = 0xA0 // DriveHead: master
	in[10] = command
	// in[12] bDriveNumber = 0: для AHCI/storahci драйвер берёт диск из хэндла.

	out := make([]byte, 16+512)
	if _, err := ioctl(h, smartRcvDriveData, in, out); err != nil {
		return nil, err
	}
	if out[4] != 0 {
		return nil, fmt.Errorf("драйвер вернул ошибку %d (IDE %d)", out[4], out[5])
	}
	return out[16:], nil
}

func readATA(h syscall.Handle, r *driveReport) error {
	id, err := smartCmd(h, 0, ataIdentify)
	if err != nil {
		return fmt.Errorf("IDENTIFY не прошёл (драйвер не пропускает SMART-запросы): %w", err)
	}
	info, err := parseIdentify(id)
	if err != nil {
		return err
	}
	// Из IDENTIFY модель и серийник точнее, чем из дескриптора.
	if info.Model != "" {
		r.ModelName = info.Model
	}
	if info.Serial != "" {
		r.SerialNumber = info.Serial
	}
	if info.Firmware != "" {
		r.FirmwareVersion = info.Firmware
	}
	r.RotationRate = info.RotationRate
	r.InterfaceSpeed.Max.String = info.SpeedMax
	r.InterfaceSpeed.Current.String = info.SpeedCurrent
	r.Trim = &trimInfo{Supported: info.Trim}

	if !info.SmartEnabled {
		return errors.New("SMART выключен на диске или в BIOS")
	}

	data, err := smartCmd(h, smartReadData, ataSmart)
	if err != nil {
		return fmt.Errorf("SMART READ DATA: %w", err)
	}
	thr, _ := smartCmd(h, smartReadThresholds, ataSmart) // пороги — по возможности

	r.ATAAttributes.Table = parseSmartAttributes(data, thr)
	fillFromATA(r)
	return nil
}

// ---------- NVMe: IOCTL_STORAGE_QUERY_PROPERTY + протокол ----------

// Буфер = STORAGE_PROPERTY_QUERY (8 байт до AdditionalParameters)
//   - STORAGE_PROTOCOL_SPECIFIC_DATA (40 байт)
//   - 512 байт под лог.
//
// STORAGE_PROTOCOL_SPECIFIC_DATA (все поля DWORD):
//
//	0 ProtocolType  4 DataType  8 RequestValue  12 RequestSubValue
//	16 ProtocolDataOffset  20 ProtocolDataLength  24 FixedReturn  28..39 SubValue2-4
//
// На выходе в начале буфера STORAGE_PROTOCOL_DATA_DESCRIPTOR:
// Version(4), Size(4), затем та же STORAGE_PROTOCOL_SPECIFIC_DATA.
func readNVMeHealth(h syscall.Handle) (*nvmeHealthLog, error) {
	const (
		protocolTypeNvme    = 3
		nvmeDataTypeLogPage = 2
		logPageHealth       = 0x02
		specSize            = 40
		logSize             = 512
	)

	try := func(propertyID uint32) (*nvmeHealthLog, error) {
		buf := make([]byte, 8+specSize+logSize)
		le := binary.LittleEndian
		le.PutUint32(buf[0:], propertyID)
		le.PutUint32(buf[4:], 0) // PropertyStandardQuery
		p := buf[8:]
		le.PutUint32(p[0:], protocolTypeNvme)
		le.PutUint32(p[4:], nvmeDataTypeLogPage)
		le.PutUint32(p[8:], logPageHealth)
		le.PutUint32(p[16:], specSize) // данные сразу после структуры
		le.PutUint32(p[20:], logSize)

		n, err := ioctl(h, ioctlStorageQueryProperty, buf, buf)
		if err != nil {
			return nil, err
		}
		off := int(le.Uint32(buf[8+16:]))
		start := 8 + off
		if off == 0 || start+logSize > int(n) {
			return nil, fmt.Errorf("неожиданный ответ: %d байт, смещение %d", n, off)
		}
		return parseNVMeHealth(buf[start : start+logSize])
	}

	log, err := try(storageDeviceProtocolSpecificProperty)
	if err != nil {
		// Некоторые сборки Win10 отвечают только на адаптерный вариант.
		if log2, err2 := try(storageAdapterProtocolSpecificProperty); err2 == nil {
			return log2, nil
		}
	}
	return log, err
}
