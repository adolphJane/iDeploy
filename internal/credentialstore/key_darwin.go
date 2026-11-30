//go:build darwin && cgo

package credentialstore

/*
#cgo CFLAGS: -Wno-deprecated-declarations
#cgo LDFLAGS: -framework Security
#include <Security/Security.h>
#include <string.h>

static const char service[] = "com.ideploy.local-credentials";
static const char account[] = "sqlite-v1";

static OSStatus readKey(void *key, UInt32 size) {
    UInt32 length = 0;
    void *data = NULL;
    OSStatus status = SecKeychainFindGenericPassword(NULL, sizeof(service) - 1, service,
        sizeof(account) - 1, account, &length, &data, NULL);
    if (status == errSecSuccess) {
        if (length == size) {
            memcpy(key, data, length);
        } else {
            status = errSecDecode;
        }
        SecKeychainItemFreeContent(NULL, data);
    }
    return status;
}

static OSStatus addKey(const void *key, UInt32 size) {
    return SecKeychainAddGenericPassword(NULL, sizeof(service) - 1, service,
        sizeof(account) - 1, account, size, key, NULL);
}
*/
import "C"

import (
	"context"
	"crypto/rand"
	"errors"
	"unsafe"
)

func localKey(ctx context.Context, allowCreate bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	read := func() C.OSStatus { return C.readKey(unsafe.Pointer(&key[0]), C.UInt32(len(key))) }
	status := read()
	if status == C.errSecItemNotFound && allowCreate {
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		status = C.addKey(unsafe.Pointer(&key[0]), C.UInt32(len(key)))
		if status == C.errSecDuplicateItem {
			status = read()
		}
	}
	if status != C.errSecSuccess {
		clear(key)
		return nil, errors.New("无法读取本机凭据加密密钥，请检查 macOS 钥匙串")
	}
	return key, nil
}
