// Code generated - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package bindings

import (
	"errors"
	"math/big"
	"strings"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/event"
)

// Reference imports to suppress errors if they are not otherwise used.
var (
	_ = errors.New
	_ = big.NewInt
	_ = strings.NewReader
	_ = ethereum.NotFound
	_ = bind.Bind
	_ = common.Big1
	_ = types.BloomLookup
	_ = event.NewSubscription
	_ = abi.ConvertType
)

// IStoragePayoutsEntry is an auto generated low-level Go binding around an user-defined struct.
type IStoragePayoutsEntry struct {
	Period             uint64
	ProviderId         uint64
	UsdMicros          uint64
	RateWeiPerMicroUsd *big.Int
	AmountWei          *big.Int
}

// StoragePayoutsMetaData contains all meta data concerning the StoragePayouts contract.
var StoragePayoutsMetaData = &bind.MetaData{
	ABI: "[{\"inputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"constructor\"},{\"inputs\":[],\"name\":\"AccessControlBadConfirmation\",\"type\":\"error\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"},{\"internalType\":\"bytes32\",\"name\":\"neededRole\",\"type\":\"bytes32\"}],\"name\":\"AccessControlUnauthorizedAccount\",\"type\":\"error\"},{\"inputs\":[],\"name\":\"EmptyBatch\",\"type\":\"error\"},{\"inputs\":[],\"name\":\"InvalidInitialization\",\"type\":\"error\"},{\"inputs\":[],\"name\":\"LengthMismatch\",\"type\":\"error\"},{\"inputs\":[],\"name\":\"NotInitializing\",\"type\":\"error\"},{\"inputs\":[],\"name\":\"NothingToWithdraw\",\"type\":\"error\"},{\"inputs\":[],\"name\":\"ReentrancyGuardReentrantCall\",\"type\":\"error\"},{\"inputs\":[],\"name\":\"SignersMustDiffer\",\"type\":\"error\"},{\"inputs\":[],\"name\":\"TransferFailed\",\"type\":\"error\"},{\"inputs\":[],\"name\":\"ZeroAddress\",\"type\":\"error\"},{\"inputs\":[],\"name\":\"ZeroAmount\",\"type\":\"error\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"capWei\",\"type\":\"uint256\"}],\"name\":\"DailyCapUpdated\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"uint64\",\"name\":\"period\",\"type\":\"uint64\"},{\"indexed\":true,\"internalType\":\"uint64\",\"name\":\"providerId\",\"type\":\"uint64\"},{\"indexed\":true,\"internalType\":\"address\",\"name\":\"payout\",\"type\":\"address\"},{\"indexed\":false,\"internalType\":\"uint64\",\"name\":\"usdMicros\",\"type\":\"uint64\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"rateWeiPerMicroUsd\",\"type\":\"uint256\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"amountWei\",\"type\":\"uint256\"}],\"name\":\"EntryPaid\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"uint64\",\"name\":\"period\",\"type\":\"uint64\"},{\"indexed\":true,\"internalType\":\"uint64\",\"name\":\"providerId\",\"type\":\"uint64\"},{\"indexed\":false,\"internalType\":\"enumIStoragePayouts.EntryStatus\",\"name\":\"status\",\"type\":\"uint8\"}],\"name\":\"EntrySkipped\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"address\",\"name\":\"from\",\"type\":\"address\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"amount\",\"type\":\"uint256\"}],\"name\":\"Funded\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":false,\"internalType\":\"uint64\",\"name\":\"version\",\"type\":\"uint64\"}],\"name\":\"Initialized\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":false,\"internalType\":\"address\",\"name\":\"signer\",\"type\":\"address\"}],\"name\":\"LayoutServiceSignerUpdated\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":false,\"internalType\":\"address\",\"name\":\"signer\",\"type\":\"address\"}],\"name\":\"PayoutSignerUpdated\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"bytes32\",\"name\":\"role\",\"type\":\"bytes32\"},{\"indexed\":true,\"internalType\":\"bytes32\",\"name\":\"previousAdminRole\",\"type\":\"bytes32\"},{\"indexed\":true,\"internalType\":\"bytes32\",\"name\":\"newAdminRole\",\"type\":\"bytes32\"}],\"name\":\"RoleAdminChanged\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"bytes32\",\"name\":\"role\",\"type\":\"bytes32\"},{\"indexed\":true,\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"},{\"indexed\":true,\"internalType\":\"address\",\"name\":\"sender\",\"type\":\"address\"}],\"name\":\"RoleGranted\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"bytes32\",\"name\":\"role\",\"type\":\"bytes32\"},{\"indexed\":true,\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"},{\"indexed\":true,\"internalType\":\"address\",\"name\":\"sender\",\"type\":\"address\"}],\"name\":\"RoleRevoked\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"address\",\"name\":\"payout\",\"type\":\"address\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"amount\",\"type\":\"uint256\"}],\"name\":\"Withdrawn\",\"type\":\"event\"},{\"inputs\":[],\"name\":\"DEFAULT_ADMIN_ROLE\",\"outputs\":[{\"internalType\":\"bytes32\",\"name\":\"\",\"type\":\"bytes32\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"DOMAIN_NAME\",\"outputs\":[{\"internalType\":\"string\",\"name\":\"\",\"type\":\"string\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"DOMAIN_SEPARATOR\",\"outputs\":[{\"internalType\":\"bytes32\",\"name\":\"\",\"type\":\"bytes32\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"DOMAIN_VERSION\",\"outputs\":[{\"internalType\":\"string\",\"name\":\"\",\"type\":\"string\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"ENTRY_TYPEHASH\",\"outputs\":[{\"internalType\":\"bytes32\",\"name\":\"\",\"type\":\"bytes32\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"day\",\"type\":\"uint256\"}],\"name\":\"creditedOn\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"dailyCapWei\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"payout\",\"type\":\"address\"}],\"name\":\"earnings\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"fund\",\"outputs\":[],\"stateMutability\":\"payable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"role\",\"type\":\"bytes32\"}],\"name\":\"getRoleAdmin\",\"outputs\":[{\"internalType\":\"bytes32\",\"name\":\"\",\"type\":\"bytes32\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"role\",\"type\":\"bytes32\"},{\"internalType\":\"uint256\",\"name\":\"index\",\"type\":\"uint256\"}],\"name\":\"getRoleMember\",\"outputs\":[{\"internalType\":\"address\",\"name\":\"\",\"type\":\"address\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"role\",\"type\":\"bytes32\"}],\"name\":\"getRoleMemberCount\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"role\",\"type\":\"bytes32\"},{\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"}],\"name\":\"grantRole\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"role\",\"type\":\"bytes32\"},{\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"}],\"name\":\"hasRole\",\"outputs\":[{\"internalType\":\"bool\",\"name\":\"\",\"type\":\"bool\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"components\":[{\"internalType\":\"uint64\",\"name\":\"period\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"providerId\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"usdMicros\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"rateWeiPerMicroUsd\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"amountWei\",\"type\":\"uint256\"}],\"internalType\":\"structIStoragePayouts.Entry\",\"name\":\"e\",\"type\":\"tuple\"}],\"name\":\"hashEntry\",\"outputs\":[{\"internalType\":\"bytes32\",\"name\":\"\",\"type\":\"bytes32\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"admin\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"providerRegistry_\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"layoutServiceSigner_\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"payoutSigner_\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"dailyCapWei_\",\"type\":\"uint256\"}],\"name\":\"initialize\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"layoutServiceSigner\",\"outputs\":[{\"internalType\":\"address\",\"name\":\"\",\"type\":\"address\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"outstandingWei\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint64\",\"name\":\"period\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"providerId\",\"type\":\"uint64\"}],\"name\":\"paid\",\"outputs\":[{\"internalType\":\"bool\",\"name\":\"\",\"type\":\"bool\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"payoutSigner\",\"outputs\":[{\"internalType\":\"address\",\"name\":\"\",\"type\":\"address\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"providerRegistry\",\"outputs\":[{\"internalType\":\"address\",\"name\":\"\",\"type\":\"address\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"role\",\"type\":\"bytes32\"},{\"internalType\":\"address\",\"name\":\"callerConfirmation\",\"type\":\"address\"}],\"name\":\"renounceRole\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"role\",\"type\":\"bytes32\"},{\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"}],\"name\":\"revokeRole\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"capWei\",\"type\":\"uint256\"}],\"name\":\"setDailyCapWei\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"signer\",\"type\":\"address\"}],\"name\":\"setLayoutServiceSigner\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"signer\",\"type\":\"address\"}],\"name\":\"setPayoutSigner\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"components\":[{\"internalType\":\"uint64\",\"name\":\"period\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"providerId\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"usdMicros\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"rateWeiPerMicroUsd\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"amountWei\",\"type\":\"uint256\"}],\"internalType\":\"structIStoragePayouts.Entry[]\",\"name\":\"entries\",\"type\":\"tuple[]\"},{\"internalType\":\"bytes[]\",\"name\":\"signatures\",\"type\":\"bytes[]\"}],\"name\":\"submit\",\"outputs\":[{\"internalType\":\"enumIStoragePayouts.EntryStatus[]\",\"name\":\"statuses\",\"type\":\"uint8[]\"}],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes4\",\"name\":\"interfaceId\",\"type\":\"bytes4\"}],\"name\":\"supportsInterface\",\"outputs\":[{\"internalType\":\"bool\",\"name\":\"\",\"type\":\"bool\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"withdraw\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"}]",
	Bin: "0x608060405234801561001057600080fd5b5061001961001e565b6100d0565b7ff0c57e16840df040f15088dc2f81fe391c3923bec73e23a9662efc9c229c6a00805468010000000000000000900460ff161561006e5760405163f92ee8a960e01b815260040160405180910390fd5b80546001600160401b03908116146100cd5780546001600160401b0319166001600160401b0390811782556040519081527fc7f505b2f371ae2175ee4913f4499e1f2633a7b5936321eed1cdaeb6115181d29060200160405180910390a15b50565b6121fb80620000e06000396000f3fe6080604052600436106101c25760003560e01c80638e779c80116100f7578063ba3ccbc111610095578063d547741f11610064578063d547741f1461062a578063deeca9711461064a578063e572352314610696578063f7013ef6146106b657600080fd5b8063ba3ccbc114610582578063c472c2eb146105b6578063c50907b8146105ea578063ca15c8731461060a57600080fd5b8063a217fddf116100d1578063a217fddf1461050b578063acb8cc4914610520578063b3f147b31461054d578063b60d42881461057a57600080fd5b80638e779c80146104ab5780639010d07c146104cb57806391d14854146104eb57600080fd5b80633ccfd60b116101645780635f2aeb161161013e5780635f2aeb161461038757806361bc1208146103bb5780636dae8e63146103f8578063796f077b1461046057600080fd5b80633ccfd60b146102f2578063543fd31314610307578063545921d91461035c57600080fd5b80632beaf911116101a05780632beaf9111461024c5780632f2ff15d1461029d5780633644e515146102bd57806336568abe146102d257600080fd5b806301ffc9a7146101c75780632216da56146101fc578063248a9ca31461021e575b600080fd5b3480156101d357600080fd5b506101e76101e2366004611c71565b6106d6565b60405190151581526020015b60405180910390f35b34801561020857600080fd5b5061021c610217366004611cb0565b610701565b005b34801561022a57600080fd5b5061023e610239366004611ccd565b6107cc565b6040519081526020016101f3565b34801561025857600080fd5b507ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e106012301546001600160a01b03165b6040516001600160a01b0390911681526020016101f3565b3480156102a957600080fd5b5061021c6102b8366004611ce6565b6107ee565b3480156102c957600080fd5b5061023e610810565b3480156102de57600080fd5b5061021c6102ed366004611ce6565b6108e9565b3480156102fe57600080fd5b5061021c610921565b34801561031357600080fd5b5061023e610322366004611cb0565b6001600160a01b031660009081527ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e106012305602052604090205490565b34801561036857600080fd5b50600080516020612186833981519152546001600160a01b0316610285565b34801561039357600080fd5b507ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e1060123035461023e565b3480156103c757600080fd5b507ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e106012302546001600160a01b0316610285565b34801561040457600080fd5b506101e7610413366004611d32565b6001600160401b0391821660009081527ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e1060123066020908152604080832093909416825291909152205460ff1690565b34801561046c57600080fd5b5061049e6040518060400160405280601281526020017130472053746f72616765205061796f75747360701b81525081565b6040516101f39190611d65565b3480156104b757600080fd5b5061021c6104c6366004611cb0565b610a81565b3480156104d757600080fd5b506102856104e6366004611db4565b610b43565b3480156104f757600080fd5b506101e7610506366004611ce6565b610b72565b34801561051757600080fd5b5061023e600081565b34801561052c57600080fd5b5061049e604051806040016040528060018152602001603160f81b81525081565b34801561055957600080fd5b5061056d610568366004611dd6565b610baa565b6040516101f39190611ed5565b61021c610f17565b34801561058e57600080fd5b5061023e7f22b208b955bea5b23ed23212dfe0f773dbf41e2434788646cdb6ecf24d4bffc881565b3480156105c257600080fd5b507ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e1060123045461023e565b3480156105f657600080fd5b5061023e610605366004611f20565b610f6f565b34801561061657600080fd5b5061023e610625366004611ccd565b610f7a565b34801561063657600080fd5b5061021c610645366004611ce6565b610fa7565b34801561065657600080fd5b5061023e610665366004611ccd565b60009081527ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e106012307602052604090205490565b3480156106a257600080fd5b5061021c6106b1366004611ccd565b610fc3565b3480156106c257600080fd5b5061021c6106d1366004611f38565b611019565b60006001600160e01b03198216635a05180f60e01b14806106fb57506106fb8261127b565b92915050565b600061070c816112b0565b6000805160206121868339815191526001600160a01b0383166107425760405163d92e233d60e01b815260040160405180910390fd5b60018101546001600160a01b039081169084160361077357604051639f67021d60e01b815260040160405180910390fd5b6002810180546001600160a01b0319166001600160a01b0385169081179091556040519081527faf9b74df2e39ff5209e8c89370695322beb3816fcb97f5c0e8c65e3d102da480906020015b60405180910390a1505050565b60009081526000805160206121a6833981519152602052604090206001015490565b6107f7826107cc565b610800816112b0565b61080a83836112bd565b50505050565b604080518082018252601281527130472053746f72616765205061796f75747360701b6020918201528151808301835260018152603160f81b9082015281517f8b73c3c69bb8fe3d512ecc4cf759cc79239f7b179b0ffacaa9a75d522b39400f818301527fee1224630cc805175d655665e32b18ee373efd73ea706e3a2e0c2ae18e959d6e818401527fc89efdaa54c0f20c7adf612882df0950f5a951637e0307cdcb4c672f298b8bc660608201524660808201523060a0808301919091528351808303909101815260c0909101909252815191012090565b6001600160a01b03811633146109125760405163334bd91960e11b815260040160405180910390fd5b61091c8282611302565b505050565b61092961133e565b3360009081527ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e10601230560205260408120546000805160206121868339815191529181900361098857604051630686827b60e51b815260040160405180910390fd5b33600090815260058301602052604081208190556004830180548392906109b0908490611fb2565b9091555050604051600090339083908381818185875af1925050503d80600081146109f7576040519150601f19603f3d011682016040523d82523d6000602084013e6109fc565b606091505b5050905080610a1e576040516312171d8360e31b815260040160405180910390fd5b60405182815233907f7084f5476618d8e60b11ef0d7d3f06914655adb8793e28ff7f018d4c76d505d59060200160405180910390a2505050610a7f60017f9b779b17422d0df92223018b32b4d1fa46e071723d6817e2486d003becc55f0055565b565b6000610a8c816112b0565b6000805160206121868339815191526001600160a01b038316610ac25760405163d92e233d60e01b815260040160405180910390fd5b60028101546001600160a01b0390811690841603610af357604051639f67021d60e01b815260040160405180910390fd5b6001810180546001600160a01b0319166001600160a01b0385169081179091556040519081527f2d8684a57af40a2a0e861444bef44f58c9d20deb96eeb879d036a972d1312d47906020016107bf565b6000828152600080516020612166833981519152602081905260408220610b6a90846113ae565b949350505050565b60009182526000805160206121a6833981519152602090815260408084206001600160a01b0393909316845291905290205460ff1690565b60606000849003610bce5760405163c2e5347d60e01b815260040160405180910390fd5b818414610bf1576040516001621398b960e31b0319815260040160405180910390fd5b6000805160206121868339815191526000610c0f6201518042611fdb565b9050856001600160401b03811115610c2957610c29611ffd565b604051908082528060200260200182016040528015610c52578160200160208202803683370190505b50925060005b86811015610f0c5736888883818110610c7357610c73612013565b905060a002019050600080610cac838a8a87818110610c9457610c94612013565b9050602002810190610ca69190612029565b886113ba565b9150915081878581518110610cc357610cc3612013565b60200260200101906007811115610cdc57610cdc611e9d565b90816007811115610cef57610cef611e9d565b9052506000826007811115610d0657610d06611e9d565b14610d7957610d1b604084016020850161206f565b6001600160401b0316610d31602085018561206f565b6001600160401b03167ff5387e2abf7eabb260d3fb68186654d668cc1d69b85d42903976b821b85a08ea84604051610d69919061208a565b60405180910390a3505050610f04565b6001600687016000610d8e602087018761206f565b6001600160401b03166001600160401b031681526020019081526020016000206000856020016020810190610dc3919061206f565b6001600160401b0316815260208082019290925260409081016000908120805460ff1916941515949094179093556001600160a01b0384168352600589019091528120805460808601359290610e1a908490612098565b925050819055508260800135866004016000828254610e399190612098565b909155505060008581526007870160205260408120805460808601359290610e62908490612098565b90915550506001600160a01b038116610e81604085016020860161206f565b6001600160401b0316610e97602086018661206f565b6001600160401b03167fc46b055ba3d4d2ee326725122aae184654353188d880050d6c2acd83d25978a1610ed1606088016040890161206f565b604080516001600160401b03929092168252606089810135602084015260808a0135838301529051918290030190a45050505b600101610c58565b505050949350505050565b34600003610f3857604051631f2a200560e01b815260040160405180910390fd5b60405134815233907f5af8184bef8e4b45eb9f6ed7734d04da38ced226495548f46e0c8ff8d7d9a5249060200160405180910390a2565b60006106fb826116cf565b6000818152600080516020612166833981519152602081905260408220610fa0906117a9565b9392505050565b610fb0826107cc565b610fb9816112b0565b61080a8383611302565b6000610fce816112b0565b81600080516020612186833981519152600301556040518281527f8925eb7e33342c248e8380fb70e3f497217013b0fd9bfca496b50b77bc90a01f9060200160405180910390a15050565b7ff0c57e16840df040f15088dc2f81fe391c3923bec73e23a9662efc9c229c6a008054600160401b810460ff1615906001600160401b031660008115801561105e5750825b90506000826001600160401b0316600114801561107a5750303b155b905081158015611088575080155b156110a65760405163f92ee8a960e01b815260040160405180910390fd5b845467ffffffffffffffff1916600117855583156110d057845460ff60401b1916600160401b1785555b6001600160a01b038a1615806110ed57506001600160a01b038916155b806110ff57506001600160a01b038816155b8061111157506001600160a01b038716155b1561112f5760405163d92e233d60e01b815260040160405180910390fd5b866001600160a01b0316886001600160a01b03160361116157604051639f67021d60e01b815260040160405180910390fd5b6111696117b3565b6111716117bb565b61117c60008b6112bd565b5060008051602061218683398151915280546001600160a01b038b81166001600160a01b0319928316179092557ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e10601230180548b84169083161790557ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e1060123028054928a16929091169190911790557ff363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e106012303869055831561126f57845460ff60401b19168555604051600181527fc7f505b2f371ae2175ee4913f4499e1f2633a7b5936321eed1cdaeb6115181d29060200160405180910390a15b50505050505050505050565b60006001600160e01b03198216637965db0b60e01b14806106fb57506301ffc9a760e01b6001600160e01b03198316146106fb565b6112ba81336117cb565b50565b6000600080516020612166833981519152816112d9858561180c565b90508015610b6a5760008581526020839052604090206112f990856118b1565b50949350505050565b60006000805160206121668339815191528161131e85856118c6565b90508015610b6a5760008581526020839052604090206112f99085611942565b7f9b779b17422d0df92223018b32b4d1fa46e071723d6817e2486d003becc55f0080546001190161138257604051633ee5aeb560e01b815260040160405180910390fd5b60029055565b60017f9b779b17422d0df92223018b32b4d1fa46e071723d6817e2486d003becc55f0055565b6000610fa08383611957565b60008060008051602061218683398151915281806114166113da8a6116cf565b89898080601f01602080910402602001604051908101604052809392919081815260200183838082843760009201919091525061198192505050565b509092509050600081600381111561143057611430611e9d565b14158061144d575060028301546001600160a01b03838116911614155b156114625760016000945094505050506116c6565b61146f60208a018a61206f565b611483906001600160401b03166001612098565b61149090620151806120ab565b4210156114a75760026000945094505050506116c6565b6006830160006114ba60208c018c61206f565b6001600160401b03166001600160401b0316815260200190815260200160002060008a60200160208101906114ef919061206f565b6001600160401b0316815260208101919091526040016000205460ff16156115215760036000945094505050506116c6565b60008061154a61153760608d0160408e0161206f565b6001600160401b03168c606001356119ce565b9150915081158061155f57508a608001358114155b1561157657600460009650965050505050506116c6565b60008560000160009054906101000a90046001600160a01b03166001600160a01b0316635c42d0798d60200160208101906115b1919061206f565b6040516001600160e01b031960e084901b1681526001600160401b039091166004820152602401608060405180830381865afa1580156115f5573d6000803e3d6000fd5b505050506040513d601f19601f8201168201806040525081019061161991906120c2565b905060008160600151600281111561163357611633611e9d565b0361164b5760056000975097505050505050506116c6565b600486015461165a9047611fb2565b8c6080013511156116785760066000975097505050505050506116c6565b600386015460008a815260078801602052604090205461169d9060808f013590612098565b11156116b65760076000975097505050505050506116c6565b6040015160009750955050505050505b94509492505050565b6000807f22b208b955bea5b23ed23212dfe0f773dbf41e2434788646cdb6ecf24d4bffc8611700602085018561206f565b611710604086016020870161206f565b611720606087016040880161206f565b6040805160208101959095526001600160401b039384169085015290821660608481019190915291166080838101919091529085013560a083015284013560c082015260e001604051602081830303815290604052805190602001209050610fa0611789610810565b8260405161190160f01b8152600281019290925260228201526042902090565b60006106fb825490565b610a7f611a19565b6117c3611a19565b610a7f611a62565b6117d58282610b72565b6118085760405163e2517d3f60e01b81526001600160a01b03821660048201526024810183905260440160405180910390fd5b5050565b60006000805160206121a68339815191526118278484610b72565b6118a7576000848152602082815260408083206001600160a01b03871684529091529020805460ff1916600117905561185d3390565b6001600160a01b0316836001600160a01b0316857f2f8788117e7eff1d82e926ec794901d17c78024a50270940304540a733656f0d60405160405180910390a460019150506106fb565b60009150506106fb565b6000610fa0836001600160a01b038416611a6a565b60006000805160206121a68339815191526118e18484610b72565b156118a7576000848152602082815260408083206001600160a01b0387168085529252808320805460ff1916905551339287917ff6391f5c32d9c69d2a47ea670b442974b53935d1edc7fd64eb21e047a839171b9190a460019150506106fb565b6000610fa0836001600160a01b038416611ab9565b600082600001828154811061196e5761196e612013565b9060005260206000200154905092915050565b600080600083516041036119bb5760208401516040850151606086015160001a6119ad88828585611ba2565b9550955095505050506119c7565b50508151600091506002905b9250925092565b600080836000036119e55750600190506000611a12565b838302838582816119f8576119f8611fc5565b0414611a0b576000809250925050611a12565b6001925090505b9250929050565b7ff0c57e16840df040f15088dc2f81fe391c3923bec73e23a9662efc9c229c6a0054600160401b900460ff16610a7f57604051631afcd79f60e31b815260040160405180910390fd5b611388611a19565b6000818152600183016020526040812054611ab1575081546001818101845560008481526020808220909301849055845484825282860190935260409020919091556106fb565b5060006106fb565b600081815260018301602052604081205480156118a7576000611add600183611fb2565b8554909150600090611af190600190611fb2565b9050808214611b56576000866000018281548110611b1157611b11612013565b9060005260206000200154905080876000018481548110611b3457611b34612013565b6000918252602080832090910192909255918252600188019052604090208390555b8554869080611b6757611b6761214f565b6001900381819060005260206000200160009055905585600101600086815260200190815260200160002060009055600193505050506106fb565b600080807f7fffffffffffffffffffffffffffffff5d576e7357a4501ddfe92f46681b20a0841115611bdd5750600091506003905082611c67565b604080516000808252602082018084528a905260ff891692820192909252606081018790526080810186905260019060a0016020604051602081039080840390855afa158015611c31573d6000803e3d6000fd5b5050604051601f1901519150506001600160a01b038116611c5d57506000925060019150829050611c67565b9250600091508190505b9450945094915050565b600060208284031215611c8357600080fd5b81356001600160e01b031981168114610fa057600080fd5b6001600160a01b03811681146112ba57600080fd5b600060208284031215611cc257600080fd5b8135610fa081611c9b565b600060208284031215611cdf57600080fd5b5035919050565b60008060408385031215611cf957600080fd5b823591506020830135611d0b81611c9b565b809150509250929050565b80356001600160401b0381168114611d2d57600080fd5b919050565b60008060408385031215611d4557600080fd5b611d4e83611d16565b9150611d5c60208401611d16565b90509250929050565b60006020808352835180602085015260005b81811015611d9357858101830151858201604001528201611d77565b506000604082860101526040601f19601f8301168501019250505092915050565b60008060408385031215611dc757600080fd5b50508035926020909101359150565b60008060008060408587031215611dec57600080fd5b84356001600160401b0380821115611e0357600080fd5b818701915087601f830112611e1757600080fd5b813581811115611e2657600080fd5b88602060a083028501011115611e3b57600080fd5b602092830196509450908601359080821115611e5657600080fd5b818701915087601f830112611e6a57600080fd5b813581811115611e7957600080fd5b8860208260051b8501011115611e8e57600080fd5b95989497505060200194505050565b634e487b7160e01b600052602160045260246000fd5b60088110611ed157634e487b7160e01b600052602160045260246000fd5b9052565b6020808252825182820181905260009190848201906040850190845b81811015611f1457611f04838551611eb3565b9284019291840191600101611ef1565b50909695505050505050565b600060a08284031215611f3257600080fd5b50919050565b600080600080600060a08688031215611f5057600080fd5b8535611f5b81611c9b565b94506020860135611f6b81611c9b565b93506040860135611f7b81611c9b565b92506060860135611f8b81611c9b565b949793965091946080013592915050565b634e487b7160e01b600052601160045260246000fd5b818103818111156106fb576106fb611f9c565b634e487b7160e01b600052601260045260246000fd5b600082611ff857634e487b7160e01b600052601260045260246000fd5b500490565b634e487b7160e01b600052604160045260246000fd5b634e487b7160e01b600052603260045260246000fd5b6000808335601e1984360301811261204057600080fd5b8301803591506001600160401b0382111561205a57600080fd5b602001915036819003821315611a1257600080fd5b60006020828403121561208157600080fd5b610fa082611d16565b602081016106fb8284611eb3565b808201808211156106fb576106fb611f9c565b80820281158282048414176106fb576106fb611f9c565b6000608082840312156120d457600080fd5b604051608081018181106001600160401b038211171561210457634e487b7160e01b600052604160045260246000fd5b60405282518152602083015161211981611c9b565b6020820152604083015161212c81611c9b565b604082015260608301516003811061214357600080fd5b60608201529392505050565b634e487b7160e01b600052603160045260246000fdfec1f6fe24621ce81ec5827caf0253cadb74709b061630e6b55e82371705932000f363efabc057842e1f3fa3577290f4b6856bff71030902446f22c8e10601230002dd7bc7dec4dceedda775e58dd541e08a116c6c53815c0bd028192f7b626800a2646970667358221220005a1f5f1d28a42deef3631b6c3441e492b7dace1d29f23eba77659b1958029564736f6c63430008180033",
}

// StoragePayoutsABI is the input ABI used to generate the binding from.
// Deprecated: Use StoragePayoutsMetaData.ABI instead.
var StoragePayoutsABI = StoragePayoutsMetaData.ABI

// StoragePayoutsBin is the compiled bytecode used for deploying new contracts.
// Deprecated: Use StoragePayoutsMetaData.Bin instead.
var StoragePayoutsBin = StoragePayoutsMetaData.Bin

// DeployStoragePayouts deploys a new Ethereum contract, binding an instance of StoragePayouts to it.
func DeployStoragePayouts(auth *bind.TransactOpts, backend bind.ContractBackend) (common.Address, *types.Transaction, *StoragePayouts, error) {
	parsed, err := StoragePayoutsMetaData.GetAbi()
	if err != nil {
		return common.Address{}, nil, nil, err
	}
	if parsed == nil {
		return common.Address{}, nil, nil, errors.New("GetABI returned nil")
	}

	address, tx, contract, err := bind.DeployContract(auth, *parsed, common.FromHex(StoragePayoutsBin), backend)
	if err != nil {
		return common.Address{}, nil, nil, err
	}
	return address, tx, &StoragePayouts{StoragePayoutsCaller: StoragePayoutsCaller{contract: contract}, StoragePayoutsTransactor: StoragePayoutsTransactor{contract: contract}, StoragePayoutsFilterer: StoragePayoutsFilterer{contract: contract}}, nil
}

// StoragePayouts is an auto generated Go binding around an Ethereum contract.
type StoragePayouts struct {
	StoragePayoutsCaller     // Read-only binding to the contract
	StoragePayoutsTransactor // Write-only binding to the contract
	StoragePayoutsFilterer   // Log filterer for contract events
}

// StoragePayoutsCaller is an auto generated read-only Go binding around an Ethereum contract.
type StoragePayoutsCaller struct {
	contract *bind.BoundContract // Generic contract wrapper for the low level calls
}

// StoragePayoutsTransactor is an auto generated write-only Go binding around an Ethereum contract.
type StoragePayoutsTransactor struct {
	contract *bind.BoundContract // Generic contract wrapper for the low level calls
}

// StoragePayoutsFilterer is an auto generated log filtering Go binding around an Ethereum contract events.
type StoragePayoutsFilterer struct {
	contract *bind.BoundContract // Generic contract wrapper for the low level calls
}

// StoragePayoutsSession is an auto generated Go binding around an Ethereum contract,
// with pre-set call and transact options.
type StoragePayoutsSession struct {
	Contract     *StoragePayouts   // Generic contract binding to set the session for
	CallOpts     bind.CallOpts     // Call options to use throughout this session
	TransactOpts bind.TransactOpts // Transaction auth options to use throughout this session
}

// StoragePayoutsCallerSession is an auto generated read-only Go binding around an Ethereum contract,
// with pre-set call options.
type StoragePayoutsCallerSession struct {
	Contract *StoragePayoutsCaller // Generic contract caller binding to set the session for
	CallOpts bind.CallOpts         // Call options to use throughout this session
}

// StoragePayoutsTransactorSession is an auto generated write-only Go binding around an Ethereum contract,
// with pre-set transact options.
type StoragePayoutsTransactorSession struct {
	Contract     *StoragePayoutsTransactor // Generic contract transactor binding to set the session for
	TransactOpts bind.TransactOpts         // Transaction auth options to use throughout this session
}

// StoragePayoutsRaw is an auto generated low-level Go binding around an Ethereum contract.
type StoragePayoutsRaw struct {
	Contract *StoragePayouts // Generic contract binding to access the raw methods on
}

// StoragePayoutsCallerRaw is an auto generated low-level read-only Go binding around an Ethereum contract.
type StoragePayoutsCallerRaw struct {
	Contract *StoragePayoutsCaller // Generic read-only contract binding to access the raw methods on
}

// StoragePayoutsTransactorRaw is an auto generated low-level write-only Go binding around an Ethereum contract.
type StoragePayoutsTransactorRaw struct {
	Contract *StoragePayoutsTransactor // Generic write-only contract binding to access the raw methods on
}

// NewStoragePayouts creates a new instance of StoragePayouts, bound to a specific deployed contract.
func NewStoragePayouts(address common.Address, backend bind.ContractBackend) (*StoragePayouts, error) {
	contract, err := bindStoragePayouts(address, backend, backend, backend)
	if err != nil {
		return nil, err
	}
	return &StoragePayouts{StoragePayoutsCaller: StoragePayoutsCaller{contract: contract}, StoragePayoutsTransactor: StoragePayoutsTransactor{contract: contract}, StoragePayoutsFilterer: StoragePayoutsFilterer{contract: contract}}, nil
}

// NewStoragePayoutsCaller creates a new read-only instance of StoragePayouts, bound to a specific deployed contract.
func NewStoragePayoutsCaller(address common.Address, caller bind.ContractCaller) (*StoragePayoutsCaller, error) {
	contract, err := bindStoragePayouts(address, caller, nil, nil)
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsCaller{contract: contract}, nil
}

// NewStoragePayoutsTransactor creates a new write-only instance of StoragePayouts, bound to a specific deployed contract.
func NewStoragePayoutsTransactor(address common.Address, transactor bind.ContractTransactor) (*StoragePayoutsTransactor, error) {
	contract, err := bindStoragePayouts(address, nil, transactor, nil)
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsTransactor{contract: contract}, nil
}

// NewStoragePayoutsFilterer creates a new log filterer instance of StoragePayouts, bound to a specific deployed contract.
func NewStoragePayoutsFilterer(address common.Address, filterer bind.ContractFilterer) (*StoragePayoutsFilterer, error) {
	contract, err := bindStoragePayouts(address, nil, nil, filterer)
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsFilterer{contract: contract}, nil
}

// bindStoragePayouts binds a generic wrapper to an already deployed contract.
func bindStoragePayouts(address common.Address, caller bind.ContractCaller, transactor bind.ContractTransactor, filterer bind.ContractFilterer) (*bind.BoundContract, error) {
	parsed, err := StoragePayoutsMetaData.GetAbi()
	if err != nil {
		return nil, err
	}
	return bind.NewBoundContract(address, *parsed, caller, transactor, filterer), nil
}

// Call invokes the (constant) contract method with params as input values and
// sets the output to result. The result type might be a single field for simple
// returns, a slice of interfaces for anonymous returns and a struct for named
// returns.
func (_StoragePayouts *StoragePayoutsRaw) Call(opts *bind.CallOpts, result *[]interface{}, method string, params ...interface{}) error {
	return _StoragePayouts.Contract.StoragePayoutsCaller.contract.Call(opts, result, method, params...)
}

// Transfer initiates a plain transaction to move funds to the contract, calling
// its default method if one is available.
func (_StoragePayouts *StoragePayoutsRaw) Transfer(opts *bind.TransactOpts) (*types.Transaction, error) {
	return _StoragePayouts.Contract.StoragePayoutsTransactor.contract.Transfer(opts)
}

// Transact invokes the (paid) contract method with params as input values.
func (_StoragePayouts *StoragePayoutsRaw) Transact(opts *bind.TransactOpts, method string, params ...interface{}) (*types.Transaction, error) {
	return _StoragePayouts.Contract.StoragePayoutsTransactor.contract.Transact(opts, method, params...)
}

// Call invokes the (constant) contract method with params as input values and
// sets the output to result. The result type might be a single field for simple
// returns, a slice of interfaces for anonymous returns and a struct for named
// returns.
func (_StoragePayouts *StoragePayoutsCallerRaw) Call(opts *bind.CallOpts, result *[]interface{}, method string, params ...interface{}) error {
	return _StoragePayouts.Contract.contract.Call(opts, result, method, params...)
}

// Transfer initiates a plain transaction to move funds to the contract, calling
// its default method if one is available.
func (_StoragePayouts *StoragePayoutsTransactorRaw) Transfer(opts *bind.TransactOpts) (*types.Transaction, error) {
	return _StoragePayouts.Contract.contract.Transfer(opts)
}

// Transact invokes the (paid) contract method with params as input values.
func (_StoragePayouts *StoragePayoutsTransactorRaw) Transact(opts *bind.TransactOpts, method string, params ...interface{}) (*types.Transaction, error) {
	return _StoragePayouts.Contract.contract.Transact(opts, method, params...)
}

// DEFAULTADMINROLE is a free data retrieval call binding the contract method 0xa217fddf.
//
// Solidity: function DEFAULT_ADMIN_ROLE() view returns(bytes32)
func (_StoragePayouts *StoragePayoutsCaller) DEFAULTADMINROLE(opts *bind.CallOpts) ([32]byte, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "DEFAULT_ADMIN_ROLE")

	if err != nil {
		return *new([32]byte), err
	}

	out0 := *abi.ConvertType(out[0], new([32]byte)).(*[32]byte)

	return out0, err

}

// DEFAULTADMINROLE is a free data retrieval call binding the contract method 0xa217fddf.
//
// Solidity: function DEFAULT_ADMIN_ROLE() view returns(bytes32)
func (_StoragePayouts *StoragePayoutsSession) DEFAULTADMINROLE() ([32]byte, error) {
	return _StoragePayouts.Contract.DEFAULTADMINROLE(&_StoragePayouts.CallOpts)
}

// DEFAULTADMINROLE is a free data retrieval call binding the contract method 0xa217fddf.
//
// Solidity: function DEFAULT_ADMIN_ROLE() view returns(bytes32)
func (_StoragePayouts *StoragePayoutsCallerSession) DEFAULTADMINROLE() ([32]byte, error) {
	return _StoragePayouts.Contract.DEFAULTADMINROLE(&_StoragePayouts.CallOpts)
}

// DOMAINNAME is a free data retrieval call binding the contract method 0x796f077b.
//
// Solidity: function DOMAIN_NAME() view returns(string)
func (_StoragePayouts *StoragePayoutsCaller) DOMAINNAME(opts *bind.CallOpts) (string, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "DOMAIN_NAME")

	if err != nil {
		return *new(string), err
	}

	out0 := *abi.ConvertType(out[0], new(string)).(*string)

	return out0, err

}

// DOMAINNAME is a free data retrieval call binding the contract method 0x796f077b.
//
// Solidity: function DOMAIN_NAME() view returns(string)
func (_StoragePayouts *StoragePayoutsSession) DOMAINNAME() (string, error) {
	return _StoragePayouts.Contract.DOMAINNAME(&_StoragePayouts.CallOpts)
}

// DOMAINNAME is a free data retrieval call binding the contract method 0x796f077b.
//
// Solidity: function DOMAIN_NAME() view returns(string)
func (_StoragePayouts *StoragePayoutsCallerSession) DOMAINNAME() (string, error) {
	return _StoragePayouts.Contract.DOMAINNAME(&_StoragePayouts.CallOpts)
}

// DOMAINSEPARATOR is a free data retrieval call binding the contract method 0x3644e515.
//
// Solidity: function DOMAIN_SEPARATOR() view returns(bytes32)
func (_StoragePayouts *StoragePayoutsCaller) DOMAINSEPARATOR(opts *bind.CallOpts) ([32]byte, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "DOMAIN_SEPARATOR")

	if err != nil {
		return *new([32]byte), err
	}

	out0 := *abi.ConvertType(out[0], new([32]byte)).(*[32]byte)

	return out0, err

}

// DOMAINSEPARATOR is a free data retrieval call binding the contract method 0x3644e515.
//
// Solidity: function DOMAIN_SEPARATOR() view returns(bytes32)
func (_StoragePayouts *StoragePayoutsSession) DOMAINSEPARATOR() ([32]byte, error) {
	return _StoragePayouts.Contract.DOMAINSEPARATOR(&_StoragePayouts.CallOpts)
}

// DOMAINSEPARATOR is a free data retrieval call binding the contract method 0x3644e515.
//
// Solidity: function DOMAIN_SEPARATOR() view returns(bytes32)
func (_StoragePayouts *StoragePayoutsCallerSession) DOMAINSEPARATOR() ([32]byte, error) {
	return _StoragePayouts.Contract.DOMAINSEPARATOR(&_StoragePayouts.CallOpts)
}

// DOMAINVERSION is a free data retrieval call binding the contract method 0xacb8cc49.
//
// Solidity: function DOMAIN_VERSION() view returns(string)
func (_StoragePayouts *StoragePayoutsCaller) DOMAINVERSION(opts *bind.CallOpts) (string, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "DOMAIN_VERSION")

	if err != nil {
		return *new(string), err
	}

	out0 := *abi.ConvertType(out[0], new(string)).(*string)

	return out0, err

}

// DOMAINVERSION is a free data retrieval call binding the contract method 0xacb8cc49.
//
// Solidity: function DOMAIN_VERSION() view returns(string)
func (_StoragePayouts *StoragePayoutsSession) DOMAINVERSION() (string, error) {
	return _StoragePayouts.Contract.DOMAINVERSION(&_StoragePayouts.CallOpts)
}

// DOMAINVERSION is a free data retrieval call binding the contract method 0xacb8cc49.
//
// Solidity: function DOMAIN_VERSION() view returns(string)
func (_StoragePayouts *StoragePayoutsCallerSession) DOMAINVERSION() (string, error) {
	return _StoragePayouts.Contract.DOMAINVERSION(&_StoragePayouts.CallOpts)
}

// ENTRYTYPEHASH is a free data retrieval call binding the contract method 0xba3ccbc1.
//
// Solidity: function ENTRY_TYPEHASH() view returns(bytes32)
func (_StoragePayouts *StoragePayoutsCaller) ENTRYTYPEHASH(opts *bind.CallOpts) ([32]byte, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "ENTRY_TYPEHASH")

	if err != nil {
		return *new([32]byte), err
	}

	out0 := *abi.ConvertType(out[0], new([32]byte)).(*[32]byte)

	return out0, err

}

// ENTRYTYPEHASH is a free data retrieval call binding the contract method 0xba3ccbc1.
//
// Solidity: function ENTRY_TYPEHASH() view returns(bytes32)
func (_StoragePayouts *StoragePayoutsSession) ENTRYTYPEHASH() ([32]byte, error) {
	return _StoragePayouts.Contract.ENTRYTYPEHASH(&_StoragePayouts.CallOpts)
}

// ENTRYTYPEHASH is a free data retrieval call binding the contract method 0xba3ccbc1.
//
// Solidity: function ENTRY_TYPEHASH() view returns(bytes32)
func (_StoragePayouts *StoragePayoutsCallerSession) ENTRYTYPEHASH() ([32]byte, error) {
	return _StoragePayouts.Contract.ENTRYTYPEHASH(&_StoragePayouts.CallOpts)
}

// CreditedOn is a free data retrieval call binding the contract method 0xdeeca971.
//
// Solidity: function creditedOn(uint256 day) view returns(uint256)
func (_StoragePayouts *StoragePayoutsCaller) CreditedOn(opts *bind.CallOpts, day *big.Int) (*big.Int, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "creditedOn", day)

	if err != nil {
		return *new(*big.Int), err
	}

	out0 := *abi.ConvertType(out[0], new(*big.Int)).(**big.Int)

	return out0, err

}

// CreditedOn is a free data retrieval call binding the contract method 0xdeeca971.
//
// Solidity: function creditedOn(uint256 day) view returns(uint256)
func (_StoragePayouts *StoragePayoutsSession) CreditedOn(day *big.Int) (*big.Int, error) {
	return _StoragePayouts.Contract.CreditedOn(&_StoragePayouts.CallOpts, day)
}

// CreditedOn is a free data retrieval call binding the contract method 0xdeeca971.
//
// Solidity: function creditedOn(uint256 day) view returns(uint256)
func (_StoragePayouts *StoragePayoutsCallerSession) CreditedOn(day *big.Int) (*big.Int, error) {
	return _StoragePayouts.Contract.CreditedOn(&_StoragePayouts.CallOpts, day)
}

// DailyCapWei is a free data retrieval call binding the contract method 0x5f2aeb16.
//
// Solidity: function dailyCapWei() view returns(uint256)
func (_StoragePayouts *StoragePayoutsCaller) DailyCapWei(opts *bind.CallOpts) (*big.Int, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "dailyCapWei")

	if err != nil {
		return *new(*big.Int), err
	}

	out0 := *abi.ConvertType(out[0], new(*big.Int)).(**big.Int)

	return out0, err

}

// DailyCapWei is a free data retrieval call binding the contract method 0x5f2aeb16.
//
// Solidity: function dailyCapWei() view returns(uint256)
func (_StoragePayouts *StoragePayoutsSession) DailyCapWei() (*big.Int, error) {
	return _StoragePayouts.Contract.DailyCapWei(&_StoragePayouts.CallOpts)
}

// DailyCapWei is a free data retrieval call binding the contract method 0x5f2aeb16.
//
// Solidity: function dailyCapWei() view returns(uint256)
func (_StoragePayouts *StoragePayoutsCallerSession) DailyCapWei() (*big.Int, error) {
	return _StoragePayouts.Contract.DailyCapWei(&_StoragePayouts.CallOpts)
}

// Earnings is a free data retrieval call binding the contract method 0x543fd313.
//
// Solidity: function earnings(address payout) view returns(uint256)
func (_StoragePayouts *StoragePayoutsCaller) Earnings(opts *bind.CallOpts, payout common.Address) (*big.Int, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "earnings", payout)

	if err != nil {
		return *new(*big.Int), err
	}

	out0 := *abi.ConvertType(out[0], new(*big.Int)).(**big.Int)

	return out0, err

}

// Earnings is a free data retrieval call binding the contract method 0x543fd313.
//
// Solidity: function earnings(address payout) view returns(uint256)
func (_StoragePayouts *StoragePayoutsSession) Earnings(payout common.Address) (*big.Int, error) {
	return _StoragePayouts.Contract.Earnings(&_StoragePayouts.CallOpts, payout)
}

// Earnings is a free data retrieval call binding the contract method 0x543fd313.
//
// Solidity: function earnings(address payout) view returns(uint256)
func (_StoragePayouts *StoragePayoutsCallerSession) Earnings(payout common.Address) (*big.Int, error) {
	return _StoragePayouts.Contract.Earnings(&_StoragePayouts.CallOpts, payout)
}

// GetRoleAdmin is a free data retrieval call binding the contract method 0x248a9ca3.
//
// Solidity: function getRoleAdmin(bytes32 role) view returns(bytes32)
func (_StoragePayouts *StoragePayoutsCaller) GetRoleAdmin(opts *bind.CallOpts, role [32]byte) ([32]byte, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "getRoleAdmin", role)

	if err != nil {
		return *new([32]byte), err
	}

	out0 := *abi.ConvertType(out[0], new([32]byte)).(*[32]byte)

	return out0, err

}

// GetRoleAdmin is a free data retrieval call binding the contract method 0x248a9ca3.
//
// Solidity: function getRoleAdmin(bytes32 role) view returns(bytes32)
func (_StoragePayouts *StoragePayoutsSession) GetRoleAdmin(role [32]byte) ([32]byte, error) {
	return _StoragePayouts.Contract.GetRoleAdmin(&_StoragePayouts.CallOpts, role)
}

// GetRoleAdmin is a free data retrieval call binding the contract method 0x248a9ca3.
//
// Solidity: function getRoleAdmin(bytes32 role) view returns(bytes32)
func (_StoragePayouts *StoragePayoutsCallerSession) GetRoleAdmin(role [32]byte) ([32]byte, error) {
	return _StoragePayouts.Contract.GetRoleAdmin(&_StoragePayouts.CallOpts, role)
}

// GetRoleMember is a free data retrieval call binding the contract method 0x9010d07c.
//
// Solidity: function getRoleMember(bytes32 role, uint256 index) view returns(address)
func (_StoragePayouts *StoragePayoutsCaller) GetRoleMember(opts *bind.CallOpts, role [32]byte, index *big.Int) (common.Address, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "getRoleMember", role, index)

	if err != nil {
		return *new(common.Address), err
	}

	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)

	return out0, err

}

// GetRoleMember is a free data retrieval call binding the contract method 0x9010d07c.
//
// Solidity: function getRoleMember(bytes32 role, uint256 index) view returns(address)
func (_StoragePayouts *StoragePayoutsSession) GetRoleMember(role [32]byte, index *big.Int) (common.Address, error) {
	return _StoragePayouts.Contract.GetRoleMember(&_StoragePayouts.CallOpts, role, index)
}

// GetRoleMember is a free data retrieval call binding the contract method 0x9010d07c.
//
// Solidity: function getRoleMember(bytes32 role, uint256 index) view returns(address)
func (_StoragePayouts *StoragePayoutsCallerSession) GetRoleMember(role [32]byte, index *big.Int) (common.Address, error) {
	return _StoragePayouts.Contract.GetRoleMember(&_StoragePayouts.CallOpts, role, index)
}

// GetRoleMemberCount is a free data retrieval call binding the contract method 0xca15c873.
//
// Solidity: function getRoleMemberCount(bytes32 role) view returns(uint256)
func (_StoragePayouts *StoragePayoutsCaller) GetRoleMemberCount(opts *bind.CallOpts, role [32]byte) (*big.Int, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "getRoleMemberCount", role)

	if err != nil {
		return *new(*big.Int), err
	}

	out0 := *abi.ConvertType(out[0], new(*big.Int)).(**big.Int)

	return out0, err

}

// GetRoleMemberCount is a free data retrieval call binding the contract method 0xca15c873.
//
// Solidity: function getRoleMemberCount(bytes32 role) view returns(uint256)
func (_StoragePayouts *StoragePayoutsSession) GetRoleMemberCount(role [32]byte) (*big.Int, error) {
	return _StoragePayouts.Contract.GetRoleMemberCount(&_StoragePayouts.CallOpts, role)
}

// GetRoleMemberCount is a free data retrieval call binding the contract method 0xca15c873.
//
// Solidity: function getRoleMemberCount(bytes32 role) view returns(uint256)
func (_StoragePayouts *StoragePayoutsCallerSession) GetRoleMemberCount(role [32]byte) (*big.Int, error) {
	return _StoragePayouts.Contract.GetRoleMemberCount(&_StoragePayouts.CallOpts, role)
}

// HasRole is a free data retrieval call binding the contract method 0x91d14854.
//
// Solidity: function hasRole(bytes32 role, address account) view returns(bool)
func (_StoragePayouts *StoragePayoutsCaller) HasRole(opts *bind.CallOpts, role [32]byte, account common.Address) (bool, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "hasRole", role, account)

	if err != nil {
		return *new(bool), err
	}

	out0 := *abi.ConvertType(out[0], new(bool)).(*bool)

	return out0, err

}

// HasRole is a free data retrieval call binding the contract method 0x91d14854.
//
// Solidity: function hasRole(bytes32 role, address account) view returns(bool)
func (_StoragePayouts *StoragePayoutsSession) HasRole(role [32]byte, account common.Address) (bool, error) {
	return _StoragePayouts.Contract.HasRole(&_StoragePayouts.CallOpts, role, account)
}

// HasRole is a free data retrieval call binding the contract method 0x91d14854.
//
// Solidity: function hasRole(bytes32 role, address account) view returns(bool)
func (_StoragePayouts *StoragePayoutsCallerSession) HasRole(role [32]byte, account common.Address) (bool, error) {
	return _StoragePayouts.Contract.HasRole(&_StoragePayouts.CallOpts, role, account)
}

// HashEntry is a free data retrieval call binding the contract method 0xc50907b8.
//
// Solidity: function hashEntry((uint64,uint64,uint64,uint256,uint256) e) view returns(bytes32)
func (_StoragePayouts *StoragePayoutsCaller) HashEntry(opts *bind.CallOpts, e IStoragePayoutsEntry) ([32]byte, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "hashEntry", e)

	if err != nil {
		return *new([32]byte), err
	}

	out0 := *abi.ConvertType(out[0], new([32]byte)).(*[32]byte)

	return out0, err

}

// HashEntry is a free data retrieval call binding the contract method 0xc50907b8.
//
// Solidity: function hashEntry((uint64,uint64,uint64,uint256,uint256) e) view returns(bytes32)
func (_StoragePayouts *StoragePayoutsSession) HashEntry(e IStoragePayoutsEntry) ([32]byte, error) {
	return _StoragePayouts.Contract.HashEntry(&_StoragePayouts.CallOpts, e)
}

// HashEntry is a free data retrieval call binding the contract method 0xc50907b8.
//
// Solidity: function hashEntry((uint64,uint64,uint64,uint256,uint256) e) view returns(bytes32)
func (_StoragePayouts *StoragePayoutsCallerSession) HashEntry(e IStoragePayoutsEntry) ([32]byte, error) {
	return _StoragePayouts.Contract.HashEntry(&_StoragePayouts.CallOpts, e)
}

// LayoutServiceSigner is a free data retrieval call binding the contract method 0x2beaf911.
//
// Solidity: function layoutServiceSigner() view returns(address)
func (_StoragePayouts *StoragePayoutsCaller) LayoutServiceSigner(opts *bind.CallOpts) (common.Address, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "layoutServiceSigner")

	if err != nil {
		return *new(common.Address), err
	}

	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)

	return out0, err

}

// LayoutServiceSigner is a free data retrieval call binding the contract method 0x2beaf911.
//
// Solidity: function layoutServiceSigner() view returns(address)
func (_StoragePayouts *StoragePayoutsSession) LayoutServiceSigner() (common.Address, error) {
	return _StoragePayouts.Contract.LayoutServiceSigner(&_StoragePayouts.CallOpts)
}

// LayoutServiceSigner is a free data retrieval call binding the contract method 0x2beaf911.
//
// Solidity: function layoutServiceSigner() view returns(address)
func (_StoragePayouts *StoragePayoutsCallerSession) LayoutServiceSigner() (common.Address, error) {
	return _StoragePayouts.Contract.LayoutServiceSigner(&_StoragePayouts.CallOpts)
}

// OutstandingWei is a free data retrieval call binding the contract method 0xc472c2eb.
//
// Solidity: function outstandingWei() view returns(uint256)
func (_StoragePayouts *StoragePayoutsCaller) OutstandingWei(opts *bind.CallOpts) (*big.Int, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "outstandingWei")

	if err != nil {
		return *new(*big.Int), err
	}

	out0 := *abi.ConvertType(out[0], new(*big.Int)).(**big.Int)

	return out0, err

}

// OutstandingWei is a free data retrieval call binding the contract method 0xc472c2eb.
//
// Solidity: function outstandingWei() view returns(uint256)
func (_StoragePayouts *StoragePayoutsSession) OutstandingWei() (*big.Int, error) {
	return _StoragePayouts.Contract.OutstandingWei(&_StoragePayouts.CallOpts)
}

// OutstandingWei is a free data retrieval call binding the contract method 0xc472c2eb.
//
// Solidity: function outstandingWei() view returns(uint256)
func (_StoragePayouts *StoragePayoutsCallerSession) OutstandingWei() (*big.Int, error) {
	return _StoragePayouts.Contract.OutstandingWei(&_StoragePayouts.CallOpts)
}

// Paid is a free data retrieval call binding the contract method 0x6dae8e63.
//
// Solidity: function paid(uint64 period, uint64 providerId) view returns(bool)
func (_StoragePayouts *StoragePayoutsCaller) Paid(opts *bind.CallOpts, period uint64, providerId uint64) (bool, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "paid", period, providerId)

	if err != nil {
		return *new(bool), err
	}

	out0 := *abi.ConvertType(out[0], new(bool)).(*bool)

	return out0, err

}

// Paid is a free data retrieval call binding the contract method 0x6dae8e63.
//
// Solidity: function paid(uint64 period, uint64 providerId) view returns(bool)
func (_StoragePayouts *StoragePayoutsSession) Paid(period uint64, providerId uint64) (bool, error) {
	return _StoragePayouts.Contract.Paid(&_StoragePayouts.CallOpts, period, providerId)
}

// Paid is a free data retrieval call binding the contract method 0x6dae8e63.
//
// Solidity: function paid(uint64 period, uint64 providerId) view returns(bool)
func (_StoragePayouts *StoragePayoutsCallerSession) Paid(period uint64, providerId uint64) (bool, error) {
	return _StoragePayouts.Contract.Paid(&_StoragePayouts.CallOpts, period, providerId)
}

// PayoutSigner is a free data retrieval call binding the contract method 0x61bc1208.
//
// Solidity: function payoutSigner() view returns(address)
func (_StoragePayouts *StoragePayoutsCaller) PayoutSigner(opts *bind.CallOpts) (common.Address, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "payoutSigner")

	if err != nil {
		return *new(common.Address), err
	}

	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)

	return out0, err

}

// PayoutSigner is a free data retrieval call binding the contract method 0x61bc1208.
//
// Solidity: function payoutSigner() view returns(address)
func (_StoragePayouts *StoragePayoutsSession) PayoutSigner() (common.Address, error) {
	return _StoragePayouts.Contract.PayoutSigner(&_StoragePayouts.CallOpts)
}

// PayoutSigner is a free data retrieval call binding the contract method 0x61bc1208.
//
// Solidity: function payoutSigner() view returns(address)
func (_StoragePayouts *StoragePayoutsCallerSession) PayoutSigner() (common.Address, error) {
	return _StoragePayouts.Contract.PayoutSigner(&_StoragePayouts.CallOpts)
}

// ProviderRegistry is a free data retrieval call binding the contract method 0x545921d9.
//
// Solidity: function providerRegistry() view returns(address)
func (_StoragePayouts *StoragePayoutsCaller) ProviderRegistry(opts *bind.CallOpts) (common.Address, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "providerRegistry")

	if err != nil {
		return *new(common.Address), err
	}

	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)

	return out0, err

}

// ProviderRegistry is a free data retrieval call binding the contract method 0x545921d9.
//
// Solidity: function providerRegistry() view returns(address)
func (_StoragePayouts *StoragePayoutsSession) ProviderRegistry() (common.Address, error) {
	return _StoragePayouts.Contract.ProviderRegistry(&_StoragePayouts.CallOpts)
}

// ProviderRegistry is a free data retrieval call binding the contract method 0x545921d9.
//
// Solidity: function providerRegistry() view returns(address)
func (_StoragePayouts *StoragePayoutsCallerSession) ProviderRegistry() (common.Address, error) {
	return _StoragePayouts.Contract.ProviderRegistry(&_StoragePayouts.CallOpts)
}

// SupportsInterface is a free data retrieval call binding the contract method 0x01ffc9a7.
//
// Solidity: function supportsInterface(bytes4 interfaceId) view returns(bool)
func (_StoragePayouts *StoragePayoutsCaller) SupportsInterface(opts *bind.CallOpts, interfaceId [4]byte) (bool, error) {
	var out []interface{}
	err := _StoragePayouts.contract.Call(opts, &out, "supportsInterface", interfaceId)

	if err != nil {
		return *new(bool), err
	}

	out0 := *abi.ConvertType(out[0], new(bool)).(*bool)

	return out0, err

}

// SupportsInterface is a free data retrieval call binding the contract method 0x01ffc9a7.
//
// Solidity: function supportsInterface(bytes4 interfaceId) view returns(bool)
func (_StoragePayouts *StoragePayoutsSession) SupportsInterface(interfaceId [4]byte) (bool, error) {
	return _StoragePayouts.Contract.SupportsInterface(&_StoragePayouts.CallOpts, interfaceId)
}

// SupportsInterface is a free data retrieval call binding the contract method 0x01ffc9a7.
//
// Solidity: function supportsInterface(bytes4 interfaceId) view returns(bool)
func (_StoragePayouts *StoragePayoutsCallerSession) SupportsInterface(interfaceId [4]byte) (bool, error) {
	return _StoragePayouts.Contract.SupportsInterface(&_StoragePayouts.CallOpts, interfaceId)
}

// Fund is a paid mutator transaction binding the contract method 0xb60d4288.
//
// Solidity: function fund() payable returns()
func (_StoragePayouts *StoragePayoutsTransactor) Fund(opts *bind.TransactOpts) (*types.Transaction, error) {
	return _StoragePayouts.contract.Transact(opts, "fund")
}

// Fund is a paid mutator transaction binding the contract method 0xb60d4288.
//
// Solidity: function fund() payable returns()
func (_StoragePayouts *StoragePayoutsSession) Fund() (*types.Transaction, error) {
	return _StoragePayouts.Contract.Fund(&_StoragePayouts.TransactOpts)
}

// Fund is a paid mutator transaction binding the contract method 0xb60d4288.
//
// Solidity: function fund() payable returns()
func (_StoragePayouts *StoragePayoutsTransactorSession) Fund() (*types.Transaction, error) {
	return _StoragePayouts.Contract.Fund(&_StoragePayouts.TransactOpts)
}

// GrantRole is a paid mutator transaction binding the contract method 0x2f2ff15d.
//
// Solidity: function grantRole(bytes32 role, address account) returns()
func (_StoragePayouts *StoragePayoutsTransactor) GrantRole(opts *bind.TransactOpts, role [32]byte, account common.Address) (*types.Transaction, error) {
	return _StoragePayouts.contract.Transact(opts, "grantRole", role, account)
}

// GrantRole is a paid mutator transaction binding the contract method 0x2f2ff15d.
//
// Solidity: function grantRole(bytes32 role, address account) returns()
func (_StoragePayouts *StoragePayoutsSession) GrantRole(role [32]byte, account common.Address) (*types.Transaction, error) {
	return _StoragePayouts.Contract.GrantRole(&_StoragePayouts.TransactOpts, role, account)
}

// GrantRole is a paid mutator transaction binding the contract method 0x2f2ff15d.
//
// Solidity: function grantRole(bytes32 role, address account) returns()
func (_StoragePayouts *StoragePayoutsTransactorSession) GrantRole(role [32]byte, account common.Address) (*types.Transaction, error) {
	return _StoragePayouts.Contract.GrantRole(&_StoragePayouts.TransactOpts, role, account)
}

// Initialize is a paid mutator transaction binding the contract method 0xf7013ef6.
//
// Solidity: function initialize(address admin, address providerRegistry_, address layoutServiceSigner_, address payoutSigner_, uint256 dailyCapWei_) returns()
func (_StoragePayouts *StoragePayoutsTransactor) Initialize(opts *bind.TransactOpts, admin common.Address, providerRegistry_ common.Address, layoutServiceSigner_ common.Address, payoutSigner_ common.Address, dailyCapWei_ *big.Int) (*types.Transaction, error) {
	return _StoragePayouts.contract.Transact(opts, "initialize", admin, providerRegistry_, layoutServiceSigner_, payoutSigner_, dailyCapWei_)
}

// Initialize is a paid mutator transaction binding the contract method 0xf7013ef6.
//
// Solidity: function initialize(address admin, address providerRegistry_, address layoutServiceSigner_, address payoutSigner_, uint256 dailyCapWei_) returns()
func (_StoragePayouts *StoragePayoutsSession) Initialize(admin common.Address, providerRegistry_ common.Address, layoutServiceSigner_ common.Address, payoutSigner_ common.Address, dailyCapWei_ *big.Int) (*types.Transaction, error) {
	return _StoragePayouts.Contract.Initialize(&_StoragePayouts.TransactOpts, admin, providerRegistry_, layoutServiceSigner_, payoutSigner_, dailyCapWei_)
}

// Initialize is a paid mutator transaction binding the contract method 0xf7013ef6.
//
// Solidity: function initialize(address admin, address providerRegistry_, address layoutServiceSigner_, address payoutSigner_, uint256 dailyCapWei_) returns()
func (_StoragePayouts *StoragePayoutsTransactorSession) Initialize(admin common.Address, providerRegistry_ common.Address, layoutServiceSigner_ common.Address, payoutSigner_ common.Address, dailyCapWei_ *big.Int) (*types.Transaction, error) {
	return _StoragePayouts.Contract.Initialize(&_StoragePayouts.TransactOpts, admin, providerRegistry_, layoutServiceSigner_, payoutSigner_, dailyCapWei_)
}

// RenounceRole is a paid mutator transaction binding the contract method 0x36568abe.
//
// Solidity: function renounceRole(bytes32 role, address callerConfirmation) returns()
func (_StoragePayouts *StoragePayoutsTransactor) RenounceRole(opts *bind.TransactOpts, role [32]byte, callerConfirmation common.Address) (*types.Transaction, error) {
	return _StoragePayouts.contract.Transact(opts, "renounceRole", role, callerConfirmation)
}

// RenounceRole is a paid mutator transaction binding the contract method 0x36568abe.
//
// Solidity: function renounceRole(bytes32 role, address callerConfirmation) returns()
func (_StoragePayouts *StoragePayoutsSession) RenounceRole(role [32]byte, callerConfirmation common.Address) (*types.Transaction, error) {
	return _StoragePayouts.Contract.RenounceRole(&_StoragePayouts.TransactOpts, role, callerConfirmation)
}

// RenounceRole is a paid mutator transaction binding the contract method 0x36568abe.
//
// Solidity: function renounceRole(bytes32 role, address callerConfirmation) returns()
func (_StoragePayouts *StoragePayoutsTransactorSession) RenounceRole(role [32]byte, callerConfirmation common.Address) (*types.Transaction, error) {
	return _StoragePayouts.Contract.RenounceRole(&_StoragePayouts.TransactOpts, role, callerConfirmation)
}

// RevokeRole is a paid mutator transaction binding the contract method 0xd547741f.
//
// Solidity: function revokeRole(bytes32 role, address account) returns()
func (_StoragePayouts *StoragePayoutsTransactor) RevokeRole(opts *bind.TransactOpts, role [32]byte, account common.Address) (*types.Transaction, error) {
	return _StoragePayouts.contract.Transact(opts, "revokeRole", role, account)
}

// RevokeRole is a paid mutator transaction binding the contract method 0xd547741f.
//
// Solidity: function revokeRole(bytes32 role, address account) returns()
func (_StoragePayouts *StoragePayoutsSession) RevokeRole(role [32]byte, account common.Address) (*types.Transaction, error) {
	return _StoragePayouts.Contract.RevokeRole(&_StoragePayouts.TransactOpts, role, account)
}

// RevokeRole is a paid mutator transaction binding the contract method 0xd547741f.
//
// Solidity: function revokeRole(bytes32 role, address account) returns()
func (_StoragePayouts *StoragePayoutsTransactorSession) RevokeRole(role [32]byte, account common.Address) (*types.Transaction, error) {
	return _StoragePayouts.Contract.RevokeRole(&_StoragePayouts.TransactOpts, role, account)
}

// SetDailyCapWei is a paid mutator transaction binding the contract method 0xe5723523.
//
// Solidity: function setDailyCapWei(uint256 capWei) returns()
func (_StoragePayouts *StoragePayoutsTransactor) SetDailyCapWei(opts *bind.TransactOpts, capWei *big.Int) (*types.Transaction, error) {
	return _StoragePayouts.contract.Transact(opts, "setDailyCapWei", capWei)
}

// SetDailyCapWei is a paid mutator transaction binding the contract method 0xe5723523.
//
// Solidity: function setDailyCapWei(uint256 capWei) returns()
func (_StoragePayouts *StoragePayoutsSession) SetDailyCapWei(capWei *big.Int) (*types.Transaction, error) {
	return _StoragePayouts.Contract.SetDailyCapWei(&_StoragePayouts.TransactOpts, capWei)
}

// SetDailyCapWei is a paid mutator transaction binding the contract method 0xe5723523.
//
// Solidity: function setDailyCapWei(uint256 capWei) returns()
func (_StoragePayouts *StoragePayoutsTransactorSession) SetDailyCapWei(capWei *big.Int) (*types.Transaction, error) {
	return _StoragePayouts.Contract.SetDailyCapWei(&_StoragePayouts.TransactOpts, capWei)
}

// SetLayoutServiceSigner is a paid mutator transaction binding the contract method 0x8e779c80.
//
// Solidity: function setLayoutServiceSigner(address signer) returns()
func (_StoragePayouts *StoragePayoutsTransactor) SetLayoutServiceSigner(opts *bind.TransactOpts, signer common.Address) (*types.Transaction, error) {
	return _StoragePayouts.contract.Transact(opts, "setLayoutServiceSigner", signer)
}

// SetLayoutServiceSigner is a paid mutator transaction binding the contract method 0x8e779c80.
//
// Solidity: function setLayoutServiceSigner(address signer) returns()
func (_StoragePayouts *StoragePayoutsSession) SetLayoutServiceSigner(signer common.Address) (*types.Transaction, error) {
	return _StoragePayouts.Contract.SetLayoutServiceSigner(&_StoragePayouts.TransactOpts, signer)
}

// SetLayoutServiceSigner is a paid mutator transaction binding the contract method 0x8e779c80.
//
// Solidity: function setLayoutServiceSigner(address signer) returns()
func (_StoragePayouts *StoragePayoutsTransactorSession) SetLayoutServiceSigner(signer common.Address) (*types.Transaction, error) {
	return _StoragePayouts.Contract.SetLayoutServiceSigner(&_StoragePayouts.TransactOpts, signer)
}

// SetPayoutSigner is a paid mutator transaction binding the contract method 0x2216da56.
//
// Solidity: function setPayoutSigner(address signer) returns()
func (_StoragePayouts *StoragePayoutsTransactor) SetPayoutSigner(opts *bind.TransactOpts, signer common.Address) (*types.Transaction, error) {
	return _StoragePayouts.contract.Transact(opts, "setPayoutSigner", signer)
}

// SetPayoutSigner is a paid mutator transaction binding the contract method 0x2216da56.
//
// Solidity: function setPayoutSigner(address signer) returns()
func (_StoragePayouts *StoragePayoutsSession) SetPayoutSigner(signer common.Address) (*types.Transaction, error) {
	return _StoragePayouts.Contract.SetPayoutSigner(&_StoragePayouts.TransactOpts, signer)
}

// SetPayoutSigner is a paid mutator transaction binding the contract method 0x2216da56.
//
// Solidity: function setPayoutSigner(address signer) returns()
func (_StoragePayouts *StoragePayoutsTransactorSession) SetPayoutSigner(signer common.Address) (*types.Transaction, error) {
	return _StoragePayouts.Contract.SetPayoutSigner(&_StoragePayouts.TransactOpts, signer)
}

// Submit is a paid mutator transaction binding the contract method 0xb3f147b3.
//
// Solidity: function submit((uint64,uint64,uint64,uint256,uint256)[] entries, bytes[] signatures) returns(uint8[] statuses)
func (_StoragePayouts *StoragePayoutsTransactor) Submit(opts *bind.TransactOpts, entries []IStoragePayoutsEntry, signatures [][]byte) (*types.Transaction, error) {
	return _StoragePayouts.contract.Transact(opts, "submit", entries, signatures)
}

// Submit is a paid mutator transaction binding the contract method 0xb3f147b3.
//
// Solidity: function submit((uint64,uint64,uint64,uint256,uint256)[] entries, bytes[] signatures) returns(uint8[] statuses)
func (_StoragePayouts *StoragePayoutsSession) Submit(entries []IStoragePayoutsEntry, signatures [][]byte) (*types.Transaction, error) {
	return _StoragePayouts.Contract.Submit(&_StoragePayouts.TransactOpts, entries, signatures)
}

// Submit is a paid mutator transaction binding the contract method 0xb3f147b3.
//
// Solidity: function submit((uint64,uint64,uint64,uint256,uint256)[] entries, bytes[] signatures) returns(uint8[] statuses)
func (_StoragePayouts *StoragePayoutsTransactorSession) Submit(entries []IStoragePayoutsEntry, signatures [][]byte) (*types.Transaction, error) {
	return _StoragePayouts.Contract.Submit(&_StoragePayouts.TransactOpts, entries, signatures)
}

// Withdraw is a paid mutator transaction binding the contract method 0x3ccfd60b.
//
// Solidity: function withdraw() returns()
func (_StoragePayouts *StoragePayoutsTransactor) Withdraw(opts *bind.TransactOpts) (*types.Transaction, error) {
	return _StoragePayouts.contract.Transact(opts, "withdraw")
}

// Withdraw is a paid mutator transaction binding the contract method 0x3ccfd60b.
//
// Solidity: function withdraw() returns()
func (_StoragePayouts *StoragePayoutsSession) Withdraw() (*types.Transaction, error) {
	return _StoragePayouts.Contract.Withdraw(&_StoragePayouts.TransactOpts)
}

// Withdraw is a paid mutator transaction binding the contract method 0x3ccfd60b.
//
// Solidity: function withdraw() returns()
func (_StoragePayouts *StoragePayoutsTransactorSession) Withdraw() (*types.Transaction, error) {
	return _StoragePayouts.Contract.Withdraw(&_StoragePayouts.TransactOpts)
}

// StoragePayoutsDailyCapUpdatedIterator is returned from FilterDailyCapUpdated and is used to iterate over the raw logs and unpacked data for DailyCapUpdated events raised by the StoragePayouts contract.
type StoragePayoutsDailyCapUpdatedIterator struct {
	Event *StoragePayoutsDailyCapUpdated // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsDailyCapUpdatedIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsDailyCapUpdated)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsDailyCapUpdated)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsDailyCapUpdatedIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsDailyCapUpdatedIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsDailyCapUpdated represents a DailyCapUpdated event raised by the StoragePayouts contract.
type StoragePayoutsDailyCapUpdated struct {
	CapWei *big.Int
	Raw    types.Log // Blockchain specific contextual infos
}

// FilterDailyCapUpdated is a free log retrieval operation binding the contract event 0x8925eb7e33342c248e8380fb70e3f497217013b0fd9bfca496b50b77bc90a01f.
//
// Solidity: event DailyCapUpdated(uint256 capWei)
func (_StoragePayouts *StoragePayoutsFilterer) FilterDailyCapUpdated(opts *bind.FilterOpts) (*StoragePayoutsDailyCapUpdatedIterator, error) {

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "DailyCapUpdated")
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsDailyCapUpdatedIterator{contract: _StoragePayouts.contract, event: "DailyCapUpdated", logs: logs, sub: sub}, nil
}

// WatchDailyCapUpdated is a free log subscription operation binding the contract event 0x8925eb7e33342c248e8380fb70e3f497217013b0fd9bfca496b50b77bc90a01f.
//
// Solidity: event DailyCapUpdated(uint256 capWei)
func (_StoragePayouts *StoragePayoutsFilterer) WatchDailyCapUpdated(opts *bind.WatchOpts, sink chan<- *StoragePayoutsDailyCapUpdated) (event.Subscription, error) {

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "DailyCapUpdated")
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsDailyCapUpdated)
				if err := _StoragePayouts.contract.UnpackLog(event, "DailyCapUpdated", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParseDailyCapUpdated is a log parse operation binding the contract event 0x8925eb7e33342c248e8380fb70e3f497217013b0fd9bfca496b50b77bc90a01f.
//
// Solidity: event DailyCapUpdated(uint256 capWei)
func (_StoragePayouts *StoragePayoutsFilterer) ParseDailyCapUpdated(log types.Log) (*StoragePayoutsDailyCapUpdated, error) {
	event := new(StoragePayoutsDailyCapUpdated)
	if err := _StoragePayouts.contract.UnpackLog(event, "DailyCapUpdated", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}

// StoragePayoutsEntryPaidIterator is returned from FilterEntryPaid and is used to iterate over the raw logs and unpacked data for EntryPaid events raised by the StoragePayouts contract.
type StoragePayoutsEntryPaidIterator struct {
	Event *StoragePayoutsEntryPaid // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsEntryPaidIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsEntryPaid)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsEntryPaid)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsEntryPaidIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsEntryPaidIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsEntryPaid represents a EntryPaid event raised by the StoragePayouts contract.
type StoragePayoutsEntryPaid struct {
	Period             uint64
	ProviderId         uint64
	Payout             common.Address
	UsdMicros          uint64
	RateWeiPerMicroUsd *big.Int
	AmountWei          *big.Int
	Raw                types.Log // Blockchain specific contextual infos
}

// FilterEntryPaid is a free log retrieval operation binding the contract event 0xc46b055ba3d4d2ee326725122aae184654353188d880050d6c2acd83d25978a1.
//
// Solidity: event EntryPaid(uint64 indexed period, uint64 indexed providerId, address indexed payout, uint64 usdMicros, uint256 rateWeiPerMicroUsd, uint256 amountWei)
func (_StoragePayouts *StoragePayoutsFilterer) FilterEntryPaid(opts *bind.FilterOpts, period []uint64, providerId []uint64, payout []common.Address) (*StoragePayoutsEntryPaidIterator, error) {

	var periodRule []interface{}
	for _, periodItem := range period {
		periodRule = append(periodRule, periodItem)
	}
	var providerIdRule []interface{}
	for _, providerIdItem := range providerId {
		providerIdRule = append(providerIdRule, providerIdItem)
	}
	var payoutRule []interface{}
	for _, payoutItem := range payout {
		payoutRule = append(payoutRule, payoutItem)
	}

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "EntryPaid", periodRule, providerIdRule, payoutRule)
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsEntryPaidIterator{contract: _StoragePayouts.contract, event: "EntryPaid", logs: logs, sub: sub}, nil
}

// WatchEntryPaid is a free log subscription operation binding the contract event 0xc46b055ba3d4d2ee326725122aae184654353188d880050d6c2acd83d25978a1.
//
// Solidity: event EntryPaid(uint64 indexed period, uint64 indexed providerId, address indexed payout, uint64 usdMicros, uint256 rateWeiPerMicroUsd, uint256 amountWei)
func (_StoragePayouts *StoragePayoutsFilterer) WatchEntryPaid(opts *bind.WatchOpts, sink chan<- *StoragePayoutsEntryPaid, period []uint64, providerId []uint64, payout []common.Address) (event.Subscription, error) {

	var periodRule []interface{}
	for _, periodItem := range period {
		periodRule = append(periodRule, periodItem)
	}
	var providerIdRule []interface{}
	for _, providerIdItem := range providerId {
		providerIdRule = append(providerIdRule, providerIdItem)
	}
	var payoutRule []interface{}
	for _, payoutItem := range payout {
		payoutRule = append(payoutRule, payoutItem)
	}

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "EntryPaid", periodRule, providerIdRule, payoutRule)
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsEntryPaid)
				if err := _StoragePayouts.contract.UnpackLog(event, "EntryPaid", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParseEntryPaid is a log parse operation binding the contract event 0xc46b055ba3d4d2ee326725122aae184654353188d880050d6c2acd83d25978a1.
//
// Solidity: event EntryPaid(uint64 indexed period, uint64 indexed providerId, address indexed payout, uint64 usdMicros, uint256 rateWeiPerMicroUsd, uint256 amountWei)
func (_StoragePayouts *StoragePayoutsFilterer) ParseEntryPaid(log types.Log) (*StoragePayoutsEntryPaid, error) {
	event := new(StoragePayoutsEntryPaid)
	if err := _StoragePayouts.contract.UnpackLog(event, "EntryPaid", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}

// StoragePayoutsEntrySkippedIterator is returned from FilterEntrySkipped and is used to iterate over the raw logs and unpacked data for EntrySkipped events raised by the StoragePayouts contract.
type StoragePayoutsEntrySkippedIterator struct {
	Event *StoragePayoutsEntrySkipped // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsEntrySkippedIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsEntrySkipped)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsEntrySkipped)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsEntrySkippedIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsEntrySkippedIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsEntrySkipped represents a EntrySkipped event raised by the StoragePayouts contract.
type StoragePayoutsEntrySkipped struct {
	Period     uint64
	ProviderId uint64
	Status     uint8
	Raw        types.Log // Blockchain specific contextual infos
}

// FilterEntrySkipped is a free log retrieval operation binding the contract event 0xf5387e2abf7eabb260d3fb68186654d668cc1d69b85d42903976b821b85a08ea.
//
// Solidity: event EntrySkipped(uint64 indexed period, uint64 indexed providerId, uint8 status)
func (_StoragePayouts *StoragePayoutsFilterer) FilterEntrySkipped(opts *bind.FilterOpts, period []uint64, providerId []uint64) (*StoragePayoutsEntrySkippedIterator, error) {

	var periodRule []interface{}
	for _, periodItem := range period {
		periodRule = append(periodRule, periodItem)
	}
	var providerIdRule []interface{}
	for _, providerIdItem := range providerId {
		providerIdRule = append(providerIdRule, providerIdItem)
	}

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "EntrySkipped", periodRule, providerIdRule)
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsEntrySkippedIterator{contract: _StoragePayouts.contract, event: "EntrySkipped", logs: logs, sub: sub}, nil
}

// WatchEntrySkipped is a free log subscription operation binding the contract event 0xf5387e2abf7eabb260d3fb68186654d668cc1d69b85d42903976b821b85a08ea.
//
// Solidity: event EntrySkipped(uint64 indexed period, uint64 indexed providerId, uint8 status)
func (_StoragePayouts *StoragePayoutsFilterer) WatchEntrySkipped(opts *bind.WatchOpts, sink chan<- *StoragePayoutsEntrySkipped, period []uint64, providerId []uint64) (event.Subscription, error) {

	var periodRule []interface{}
	for _, periodItem := range period {
		periodRule = append(periodRule, periodItem)
	}
	var providerIdRule []interface{}
	for _, providerIdItem := range providerId {
		providerIdRule = append(providerIdRule, providerIdItem)
	}

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "EntrySkipped", periodRule, providerIdRule)
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsEntrySkipped)
				if err := _StoragePayouts.contract.UnpackLog(event, "EntrySkipped", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParseEntrySkipped is a log parse operation binding the contract event 0xf5387e2abf7eabb260d3fb68186654d668cc1d69b85d42903976b821b85a08ea.
//
// Solidity: event EntrySkipped(uint64 indexed period, uint64 indexed providerId, uint8 status)
func (_StoragePayouts *StoragePayoutsFilterer) ParseEntrySkipped(log types.Log) (*StoragePayoutsEntrySkipped, error) {
	event := new(StoragePayoutsEntrySkipped)
	if err := _StoragePayouts.contract.UnpackLog(event, "EntrySkipped", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}

// StoragePayoutsFundedIterator is returned from FilterFunded and is used to iterate over the raw logs and unpacked data for Funded events raised by the StoragePayouts contract.
type StoragePayoutsFundedIterator struct {
	Event *StoragePayoutsFunded // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsFundedIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsFunded)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsFunded)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsFundedIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsFundedIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsFunded represents a Funded event raised by the StoragePayouts contract.
type StoragePayoutsFunded struct {
	From   common.Address
	Amount *big.Int
	Raw    types.Log // Blockchain specific contextual infos
}

// FilterFunded is a free log retrieval operation binding the contract event 0x5af8184bef8e4b45eb9f6ed7734d04da38ced226495548f46e0c8ff8d7d9a524.
//
// Solidity: event Funded(address indexed from, uint256 amount)
func (_StoragePayouts *StoragePayoutsFilterer) FilterFunded(opts *bind.FilterOpts, from []common.Address) (*StoragePayoutsFundedIterator, error) {

	var fromRule []interface{}
	for _, fromItem := range from {
		fromRule = append(fromRule, fromItem)
	}

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "Funded", fromRule)
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsFundedIterator{contract: _StoragePayouts.contract, event: "Funded", logs: logs, sub: sub}, nil
}

// WatchFunded is a free log subscription operation binding the contract event 0x5af8184bef8e4b45eb9f6ed7734d04da38ced226495548f46e0c8ff8d7d9a524.
//
// Solidity: event Funded(address indexed from, uint256 amount)
func (_StoragePayouts *StoragePayoutsFilterer) WatchFunded(opts *bind.WatchOpts, sink chan<- *StoragePayoutsFunded, from []common.Address) (event.Subscription, error) {

	var fromRule []interface{}
	for _, fromItem := range from {
		fromRule = append(fromRule, fromItem)
	}

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "Funded", fromRule)
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsFunded)
				if err := _StoragePayouts.contract.UnpackLog(event, "Funded", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParseFunded is a log parse operation binding the contract event 0x5af8184bef8e4b45eb9f6ed7734d04da38ced226495548f46e0c8ff8d7d9a524.
//
// Solidity: event Funded(address indexed from, uint256 amount)
func (_StoragePayouts *StoragePayoutsFilterer) ParseFunded(log types.Log) (*StoragePayoutsFunded, error) {
	event := new(StoragePayoutsFunded)
	if err := _StoragePayouts.contract.UnpackLog(event, "Funded", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}

// StoragePayoutsInitializedIterator is returned from FilterInitialized and is used to iterate over the raw logs and unpacked data for Initialized events raised by the StoragePayouts contract.
type StoragePayoutsInitializedIterator struct {
	Event *StoragePayoutsInitialized // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsInitializedIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsInitialized)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsInitialized)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsInitializedIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsInitializedIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsInitialized represents a Initialized event raised by the StoragePayouts contract.
type StoragePayoutsInitialized struct {
	Version uint64
	Raw     types.Log // Blockchain specific contextual infos
}

// FilterInitialized is a free log retrieval operation binding the contract event 0xc7f505b2f371ae2175ee4913f4499e1f2633a7b5936321eed1cdaeb6115181d2.
//
// Solidity: event Initialized(uint64 version)
func (_StoragePayouts *StoragePayoutsFilterer) FilterInitialized(opts *bind.FilterOpts) (*StoragePayoutsInitializedIterator, error) {

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "Initialized")
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsInitializedIterator{contract: _StoragePayouts.contract, event: "Initialized", logs: logs, sub: sub}, nil
}

// WatchInitialized is a free log subscription operation binding the contract event 0xc7f505b2f371ae2175ee4913f4499e1f2633a7b5936321eed1cdaeb6115181d2.
//
// Solidity: event Initialized(uint64 version)
func (_StoragePayouts *StoragePayoutsFilterer) WatchInitialized(opts *bind.WatchOpts, sink chan<- *StoragePayoutsInitialized) (event.Subscription, error) {

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "Initialized")
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsInitialized)
				if err := _StoragePayouts.contract.UnpackLog(event, "Initialized", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParseInitialized is a log parse operation binding the contract event 0xc7f505b2f371ae2175ee4913f4499e1f2633a7b5936321eed1cdaeb6115181d2.
//
// Solidity: event Initialized(uint64 version)
func (_StoragePayouts *StoragePayoutsFilterer) ParseInitialized(log types.Log) (*StoragePayoutsInitialized, error) {
	event := new(StoragePayoutsInitialized)
	if err := _StoragePayouts.contract.UnpackLog(event, "Initialized", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}

// StoragePayoutsLayoutServiceSignerUpdatedIterator is returned from FilterLayoutServiceSignerUpdated and is used to iterate over the raw logs and unpacked data for LayoutServiceSignerUpdated events raised by the StoragePayouts contract.
type StoragePayoutsLayoutServiceSignerUpdatedIterator struct {
	Event *StoragePayoutsLayoutServiceSignerUpdated // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsLayoutServiceSignerUpdatedIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsLayoutServiceSignerUpdated)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsLayoutServiceSignerUpdated)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsLayoutServiceSignerUpdatedIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsLayoutServiceSignerUpdatedIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsLayoutServiceSignerUpdated represents a LayoutServiceSignerUpdated event raised by the StoragePayouts contract.
type StoragePayoutsLayoutServiceSignerUpdated struct {
	Signer common.Address
	Raw    types.Log // Blockchain specific contextual infos
}

// FilterLayoutServiceSignerUpdated is a free log retrieval operation binding the contract event 0x2d8684a57af40a2a0e861444bef44f58c9d20deb96eeb879d036a972d1312d47.
//
// Solidity: event LayoutServiceSignerUpdated(address signer)
func (_StoragePayouts *StoragePayoutsFilterer) FilterLayoutServiceSignerUpdated(opts *bind.FilterOpts) (*StoragePayoutsLayoutServiceSignerUpdatedIterator, error) {

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "LayoutServiceSignerUpdated")
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsLayoutServiceSignerUpdatedIterator{contract: _StoragePayouts.contract, event: "LayoutServiceSignerUpdated", logs: logs, sub: sub}, nil
}

// WatchLayoutServiceSignerUpdated is a free log subscription operation binding the contract event 0x2d8684a57af40a2a0e861444bef44f58c9d20deb96eeb879d036a972d1312d47.
//
// Solidity: event LayoutServiceSignerUpdated(address signer)
func (_StoragePayouts *StoragePayoutsFilterer) WatchLayoutServiceSignerUpdated(opts *bind.WatchOpts, sink chan<- *StoragePayoutsLayoutServiceSignerUpdated) (event.Subscription, error) {

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "LayoutServiceSignerUpdated")
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsLayoutServiceSignerUpdated)
				if err := _StoragePayouts.contract.UnpackLog(event, "LayoutServiceSignerUpdated", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParseLayoutServiceSignerUpdated is a log parse operation binding the contract event 0x2d8684a57af40a2a0e861444bef44f58c9d20deb96eeb879d036a972d1312d47.
//
// Solidity: event LayoutServiceSignerUpdated(address signer)
func (_StoragePayouts *StoragePayoutsFilterer) ParseLayoutServiceSignerUpdated(log types.Log) (*StoragePayoutsLayoutServiceSignerUpdated, error) {
	event := new(StoragePayoutsLayoutServiceSignerUpdated)
	if err := _StoragePayouts.contract.UnpackLog(event, "LayoutServiceSignerUpdated", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}

// StoragePayoutsPayoutSignerUpdatedIterator is returned from FilterPayoutSignerUpdated and is used to iterate over the raw logs and unpacked data for PayoutSignerUpdated events raised by the StoragePayouts contract.
type StoragePayoutsPayoutSignerUpdatedIterator struct {
	Event *StoragePayoutsPayoutSignerUpdated // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsPayoutSignerUpdatedIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsPayoutSignerUpdated)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsPayoutSignerUpdated)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsPayoutSignerUpdatedIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsPayoutSignerUpdatedIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsPayoutSignerUpdated represents a PayoutSignerUpdated event raised by the StoragePayouts contract.
type StoragePayoutsPayoutSignerUpdated struct {
	Signer common.Address
	Raw    types.Log // Blockchain specific contextual infos
}

// FilterPayoutSignerUpdated is a free log retrieval operation binding the contract event 0xaf9b74df2e39ff5209e8c89370695322beb3816fcb97f5c0e8c65e3d102da480.
//
// Solidity: event PayoutSignerUpdated(address signer)
func (_StoragePayouts *StoragePayoutsFilterer) FilterPayoutSignerUpdated(opts *bind.FilterOpts) (*StoragePayoutsPayoutSignerUpdatedIterator, error) {

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "PayoutSignerUpdated")
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsPayoutSignerUpdatedIterator{contract: _StoragePayouts.contract, event: "PayoutSignerUpdated", logs: logs, sub: sub}, nil
}

// WatchPayoutSignerUpdated is a free log subscription operation binding the contract event 0xaf9b74df2e39ff5209e8c89370695322beb3816fcb97f5c0e8c65e3d102da480.
//
// Solidity: event PayoutSignerUpdated(address signer)
func (_StoragePayouts *StoragePayoutsFilterer) WatchPayoutSignerUpdated(opts *bind.WatchOpts, sink chan<- *StoragePayoutsPayoutSignerUpdated) (event.Subscription, error) {

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "PayoutSignerUpdated")
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsPayoutSignerUpdated)
				if err := _StoragePayouts.contract.UnpackLog(event, "PayoutSignerUpdated", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParsePayoutSignerUpdated is a log parse operation binding the contract event 0xaf9b74df2e39ff5209e8c89370695322beb3816fcb97f5c0e8c65e3d102da480.
//
// Solidity: event PayoutSignerUpdated(address signer)
func (_StoragePayouts *StoragePayoutsFilterer) ParsePayoutSignerUpdated(log types.Log) (*StoragePayoutsPayoutSignerUpdated, error) {
	event := new(StoragePayoutsPayoutSignerUpdated)
	if err := _StoragePayouts.contract.UnpackLog(event, "PayoutSignerUpdated", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}

// StoragePayoutsRoleAdminChangedIterator is returned from FilterRoleAdminChanged and is used to iterate over the raw logs and unpacked data for RoleAdminChanged events raised by the StoragePayouts contract.
type StoragePayoutsRoleAdminChangedIterator struct {
	Event *StoragePayoutsRoleAdminChanged // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsRoleAdminChangedIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsRoleAdminChanged)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsRoleAdminChanged)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsRoleAdminChangedIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsRoleAdminChangedIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsRoleAdminChanged represents a RoleAdminChanged event raised by the StoragePayouts contract.
type StoragePayoutsRoleAdminChanged struct {
	Role              [32]byte
	PreviousAdminRole [32]byte
	NewAdminRole      [32]byte
	Raw               types.Log // Blockchain specific contextual infos
}

// FilterRoleAdminChanged is a free log retrieval operation binding the contract event 0xbd79b86ffe0ab8e8776151514217cd7cacd52c909f66475c3af44e129f0b00ff.
//
// Solidity: event RoleAdminChanged(bytes32 indexed role, bytes32 indexed previousAdminRole, bytes32 indexed newAdminRole)
func (_StoragePayouts *StoragePayoutsFilterer) FilterRoleAdminChanged(opts *bind.FilterOpts, role [][32]byte, previousAdminRole [][32]byte, newAdminRole [][32]byte) (*StoragePayoutsRoleAdminChangedIterator, error) {

	var roleRule []interface{}
	for _, roleItem := range role {
		roleRule = append(roleRule, roleItem)
	}
	var previousAdminRoleRule []interface{}
	for _, previousAdminRoleItem := range previousAdminRole {
		previousAdminRoleRule = append(previousAdminRoleRule, previousAdminRoleItem)
	}
	var newAdminRoleRule []interface{}
	for _, newAdminRoleItem := range newAdminRole {
		newAdminRoleRule = append(newAdminRoleRule, newAdminRoleItem)
	}

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "RoleAdminChanged", roleRule, previousAdminRoleRule, newAdminRoleRule)
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsRoleAdminChangedIterator{contract: _StoragePayouts.contract, event: "RoleAdminChanged", logs: logs, sub: sub}, nil
}

// WatchRoleAdminChanged is a free log subscription operation binding the contract event 0xbd79b86ffe0ab8e8776151514217cd7cacd52c909f66475c3af44e129f0b00ff.
//
// Solidity: event RoleAdminChanged(bytes32 indexed role, bytes32 indexed previousAdminRole, bytes32 indexed newAdminRole)
func (_StoragePayouts *StoragePayoutsFilterer) WatchRoleAdminChanged(opts *bind.WatchOpts, sink chan<- *StoragePayoutsRoleAdminChanged, role [][32]byte, previousAdminRole [][32]byte, newAdminRole [][32]byte) (event.Subscription, error) {

	var roleRule []interface{}
	for _, roleItem := range role {
		roleRule = append(roleRule, roleItem)
	}
	var previousAdminRoleRule []interface{}
	for _, previousAdminRoleItem := range previousAdminRole {
		previousAdminRoleRule = append(previousAdminRoleRule, previousAdminRoleItem)
	}
	var newAdminRoleRule []interface{}
	for _, newAdminRoleItem := range newAdminRole {
		newAdminRoleRule = append(newAdminRoleRule, newAdminRoleItem)
	}

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "RoleAdminChanged", roleRule, previousAdminRoleRule, newAdminRoleRule)
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsRoleAdminChanged)
				if err := _StoragePayouts.contract.UnpackLog(event, "RoleAdminChanged", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParseRoleAdminChanged is a log parse operation binding the contract event 0xbd79b86ffe0ab8e8776151514217cd7cacd52c909f66475c3af44e129f0b00ff.
//
// Solidity: event RoleAdminChanged(bytes32 indexed role, bytes32 indexed previousAdminRole, bytes32 indexed newAdminRole)
func (_StoragePayouts *StoragePayoutsFilterer) ParseRoleAdminChanged(log types.Log) (*StoragePayoutsRoleAdminChanged, error) {
	event := new(StoragePayoutsRoleAdminChanged)
	if err := _StoragePayouts.contract.UnpackLog(event, "RoleAdminChanged", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}

// StoragePayoutsRoleGrantedIterator is returned from FilterRoleGranted and is used to iterate over the raw logs and unpacked data for RoleGranted events raised by the StoragePayouts contract.
type StoragePayoutsRoleGrantedIterator struct {
	Event *StoragePayoutsRoleGranted // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsRoleGrantedIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsRoleGranted)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsRoleGranted)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsRoleGrantedIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsRoleGrantedIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsRoleGranted represents a RoleGranted event raised by the StoragePayouts contract.
type StoragePayoutsRoleGranted struct {
	Role    [32]byte
	Account common.Address
	Sender  common.Address
	Raw     types.Log // Blockchain specific contextual infos
}

// FilterRoleGranted is a free log retrieval operation binding the contract event 0x2f8788117e7eff1d82e926ec794901d17c78024a50270940304540a733656f0d.
//
// Solidity: event RoleGranted(bytes32 indexed role, address indexed account, address indexed sender)
func (_StoragePayouts *StoragePayoutsFilterer) FilterRoleGranted(opts *bind.FilterOpts, role [][32]byte, account []common.Address, sender []common.Address) (*StoragePayoutsRoleGrantedIterator, error) {

	var roleRule []interface{}
	for _, roleItem := range role {
		roleRule = append(roleRule, roleItem)
	}
	var accountRule []interface{}
	for _, accountItem := range account {
		accountRule = append(accountRule, accountItem)
	}
	var senderRule []interface{}
	for _, senderItem := range sender {
		senderRule = append(senderRule, senderItem)
	}

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "RoleGranted", roleRule, accountRule, senderRule)
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsRoleGrantedIterator{contract: _StoragePayouts.contract, event: "RoleGranted", logs: logs, sub: sub}, nil
}

// WatchRoleGranted is a free log subscription operation binding the contract event 0x2f8788117e7eff1d82e926ec794901d17c78024a50270940304540a733656f0d.
//
// Solidity: event RoleGranted(bytes32 indexed role, address indexed account, address indexed sender)
func (_StoragePayouts *StoragePayoutsFilterer) WatchRoleGranted(opts *bind.WatchOpts, sink chan<- *StoragePayoutsRoleGranted, role [][32]byte, account []common.Address, sender []common.Address) (event.Subscription, error) {

	var roleRule []interface{}
	for _, roleItem := range role {
		roleRule = append(roleRule, roleItem)
	}
	var accountRule []interface{}
	for _, accountItem := range account {
		accountRule = append(accountRule, accountItem)
	}
	var senderRule []interface{}
	for _, senderItem := range sender {
		senderRule = append(senderRule, senderItem)
	}

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "RoleGranted", roleRule, accountRule, senderRule)
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsRoleGranted)
				if err := _StoragePayouts.contract.UnpackLog(event, "RoleGranted", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParseRoleGranted is a log parse operation binding the contract event 0x2f8788117e7eff1d82e926ec794901d17c78024a50270940304540a733656f0d.
//
// Solidity: event RoleGranted(bytes32 indexed role, address indexed account, address indexed sender)
func (_StoragePayouts *StoragePayoutsFilterer) ParseRoleGranted(log types.Log) (*StoragePayoutsRoleGranted, error) {
	event := new(StoragePayoutsRoleGranted)
	if err := _StoragePayouts.contract.UnpackLog(event, "RoleGranted", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}

// StoragePayoutsRoleRevokedIterator is returned from FilterRoleRevoked and is used to iterate over the raw logs and unpacked data for RoleRevoked events raised by the StoragePayouts contract.
type StoragePayoutsRoleRevokedIterator struct {
	Event *StoragePayoutsRoleRevoked // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsRoleRevokedIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsRoleRevoked)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsRoleRevoked)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsRoleRevokedIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsRoleRevokedIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsRoleRevoked represents a RoleRevoked event raised by the StoragePayouts contract.
type StoragePayoutsRoleRevoked struct {
	Role    [32]byte
	Account common.Address
	Sender  common.Address
	Raw     types.Log // Blockchain specific contextual infos
}

// FilterRoleRevoked is a free log retrieval operation binding the contract event 0xf6391f5c32d9c69d2a47ea670b442974b53935d1edc7fd64eb21e047a839171b.
//
// Solidity: event RoleRevoked(bytes32 indexed role, address indexed account, address indexed sender)
func (_StoragePayouts *StoragePayoutsFilterer) FilterRoleRevoked(opts *bind.FilterOpts, role [][32]byte, account []common.Address, sender []common.Address) (*StoragePayoutsRoleRevokedIterator, error) {

	var roleRule []interface{}
	for _, roleItem := range role {
		roleRule = append(roleRule, roleItem)
	}
	var accountRule []interface{}
	for _, accountItem := range account {
		accountRule = append(accountRule, accountItem)
	}
	var senderRule []interface{}
	for _, senderItem := range sender {
		senderRule = append(senderRule, senderItem)
	}

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "RoleRevoked", roleRule, accountRule, senderRule)
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsRoleRevokedIterator{contract: _StoragePayouts.contract, event: "RoleRevoked", logs: logs, sub: sub}, nil
}

// WatchRoleRevoked is a free log subscription operation binding the contract event 0xf6391f5c32d9c69d2a47ea670b442974b53935d1edc7fd64eb21e047a839171b.
//
// Solidity: event RoleRevoked(bytes32 indexed role, address indexed account, address indexed sender)
func (_StoragePayouts *StoragePayoutsFilterer) WatchRoleRevoked(opts *bind.WatchOpts, sink chan<- *StoragePayoutsRoleRevoked, role [][32]byte, account []common.Address, sender []common.Address) (event.Subscription, error) {

	var roleRule []interface{}
	for _, roleItem := range role {
		roleRule = append(roleRule, roleItem)
	}
	var accountRule []interface{}
	for _, accountItem := range account {
		accountRule = append(accountRule, accountItem)
	}
	var senderRule []interface{}
	for _, senderItem := range sender {
		senderRule = append(senderRule, senderItem)
	}

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "RoleRevoked", roleRule, accountRule, senderRule)
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsRoleRevoked)
				if err := _StoragePayouts.contract.UnpackLog(event, "RoleRevoked", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParseRoleRevoked is a log parse operation binding the contract event 0xf6391f5c32d9c69d2a47ea670b442974b53935d1edc7fd64eb21e047a839171b.
//
// Solidity: event RoleRevoked(bytes32 indexed role, address indexed account, address indexed sender)
func (_StoragePayouts *StoragePayoutsFilterer) ParseRoleRevoked(log types.Log) (*StoragePayoutsRoleRevoked, error) {
	event := new(StoragePayoutsRoleRevoked)
	if err := _StoragePayouts.contract.UnpackLog(event, "RoleRevoked", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}

// StoragePayoutsWithdrawnIterator is returned from FilterWithdrawn and is used to iterate over the raw logs and unpacked data for Withdrawn events raised by the StoragePayouts contract.
type StoragePayoutsWithdrawnIterator struct {
	Event *StoragePayoutsWithdrawn // Event containing the contract specifics and raw log

	contract *bind.BoundContract // Generic contract to use for unpacking event data
	event    string              // Event name to use for unpacking event data

	logs chan types.Log        // Log channel receiving the found contract events
	sub  ethereum.Subscription // Subscription for errors, completion and termination
	done bool                  // Whether the subscription completed delivering logs
	fail error                 // Occurred error to stop iteration
}

// Next advances the iterator to the subsequent event, returning whether there
// are any more events found. In case of a retrieval or parsing error, false is
// returned and Error() can be queried for the exact failure.
func (it *StoragePayoutsWithdrawnIterator) Next() bool {
	// If the iterator failed, stop iterating
	if it.fail != nil {
		return false
	}
	// If the iterator completed, deliver directly whatever's available
	if it.done {
		select {
		case log := <-it.logs:
			it.Event = new(StoragePayoutsWithdrawn)
			if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
				it.fail = err
				return false
			}
			it.Event.Raw = log
			return true

		default:
			return false
		}
	}
	// Iterator still in progress, wait for either a data or an error event
	select {
	case log := <-it.logs:
		it.Event = new(StoragePayoutsWithdrawn)
		if err := it.contract.UnpackLog(it.Event, it.event, log); err != nil {
			it.fail = err
			return false
		}
		it.Event.Raw = log
		return true

	case err := <-it.sub.Err():
		it.done = true
		it.fail = err
		return it.Next()
	}
}

// Error returns any retrieval or parsing error occurred during filtering.
func (it *StoragePayoutsWithdrawnIterator) Error() error {
	return it.fail
}

// Close terminates the iteration process, releasing any pending underlying
// resources.
func (it *StoragePayoutsWithdrawnIterator) Close() error {
	it.sub.Unsubscribe()
	return nil
}

// StoragePayoutsWithdrawn represents a Withdrawn event raised by the StoragePayouts contract.
type StoragePayoutsWithdrawn struct {
	Payout common.Address
	Amount *big.Int
	Raw    types.Log // Blockchain specific contextual infos
}

// FilterWithdrawn is a free log retrieval operation binding the contract event 0x7084f5476618d8e60b11ef0d7d3f06914655adb8793e28ff7f018d4c76d505d5.
//
// Solidity: event Withdrawn(address indexed payout, uint256 amount)
func (_StoragePayouts *StoragePayoutsFilterer) FilterWithdrawn(opts *bind.FilterOpts, payout []common.Address) (*StoragePayoutsWithdrawnIterator, error) {

	var payoutRule []interface{}
	for _, payoutItem := range payout {
		payoutRule = append(payoutRule, payoutItem)
	}

	logs, sub, err := _StoragePayouts.contract.FilterLogs(opts, "Withdrawn", payoutRule)
	if err != nil {
		return nil, err
	}
	return &StoragePayoutsWithdrawnIterator{contract: _StoragePayouts.contract, event: "Withdrawn", logs: logs, sub: sub}, nil
}

// WatchWithdrawn is a free log subscription operation binding the contract event 0x7084f5476618d8e60b11ef0d7d3f06914655adb8793e28ff7f018d4c76d505d5.
//
// Solidity: event Withdrawn(address indexed payout, uint256 amount)
func (_StoragePayouts *StoragePayoutsFilterer) WatchWithdrawn(opts *bind.WatchOpts, sink chan<- *StoragePayoutsWithdrawn, payout []common.Address) (event.Subscription, error) {

	var payoutRule []interface{}
	for _, payoutItem := range payout {
		payoutRule = append(payoutRule, payoutItem)
	}

	logs, sub, err := _StoragePayouts.contract.WatchLogs(opts, "Withdrawn", payoutRule)
	if err != nil {
		return nil, err
	}
	return event.NewSubscription(func(quit <-chan struct{}) error {
		defer sub.Unsubscribe()
		for {
			select {
			case log := <-logs:
				// New log arrived, parse the event and forward to the user
				event := new(StoragePayoutsWithdrawn)
				if err := _StoragePayouts.contract.UnpackLog(event, "Withdrawn", log); err != nil {
					return err
				}
				event.Raw = log

				select {
				case sink <- event:
				case err := <-sub.Err():
					return err
				case <-quit:
					return nil
				}
			case err := <-sub.Err():
				return err
			case <-quit:
				return nil
			}
		}
	}), nil
}

// ParseWithdrawn is a log parse operation binding the contract event 0x7084f5476618d8e60b11ef0d7d3f06914655adb8793e28ff7f018d4c76d505d5.
//
// Solidity: event Withdrawn(address indexed payout, uint256 amount)
func (_StoragePayouts *StoragePayoutsFilterer) ParseWithdrawn(log types.Log) (*StoragePayoutsWithdrawn, error) {
	event := new(StoragePayoutsWithdrawn)
	if err := _StoragePayouts.contract.UnpackLog(event, "Withdrawn", log); err != nil {
		return nil, err
	}
	event.Raw = log
	return event, nil
}
