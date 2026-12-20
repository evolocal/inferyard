package desktop

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"

	"github.com/egoist/mygo"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const (
	trayMenuMaxRunes    = 36
	trayTooltipMaxUTF16 = 124
)

var trayAssetB64 = map[string]string{
	"idle":     "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAYAAACqaXHeAAABh0lEQVR42u2aURGDMBBEIwEJkVAJSEACEioBB5VQCUiIhEpAAhIozPDRDyi5zV2SdnZn7o9ur48jWSjOURRFURRFHeu21mutJaJe+/FHaiM9WrDPGP8Z8Y/98Z8QjjRGfj6AAEKk/yg1XoBK9emFPfYK/VUFYBL2OP0bgK3ukf3dlfozBzAKPbYFq7nordmPk/gWWwNawGe46G0APNtSACQr9ecU+BMvD5x9aIfRBOABr+eJ1xPw8qUBaDWuCTI7AI3R1byUsgNIXbwsFlMIwPClnMH2FRLOfmMBIFVIgAnOLlBlB4BEWGlNGk1aAuiNAfS1A3DgWFveVmfZBVIjsuWDlewALKYgKE5oFgBeGYD/NQBoRFaNvKUBIBFZNfKWBoBGZLXIWwOAJmEKkiNvDQDQiKwSeWsBgETkyRmqBIChhmufAAggz80QARAAAfwmgJSHotwFCIAACIAACIAACIAACIAACKB6AFovS0vUCb+zswSg9bq8VA93/R/BvB9HURRFURQF6Q3NJ2MRRIDJ1QAAAABJRU5ErkJggg==",
	"ok_l":     "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAYAAACqaXHeAAAChUlEQVR42u2azU7CQBDHkU+BAkURIcakwRDjSX0DTh48efNmSHwBHoE34OLdR/AROHnmEXwEHgGdQ5PaLO3O7HS7bWaSSUi7ncz+urvz3y2VipiYmJiYmJiYwmqN1kP/PNgNJ7eHNId20F4Vp97sLHRiQDtKnjrx/fF8j46v2/koBFUcz7/60nm+d3a9pQCA53TiQx6owJjOh24ap9keLDE5QnvT/JwCMLiY/WByhPalAgDe6g5XOvlBO478MgeguwZEF6yTatVPyg3uQztM3NzWAN0qEPW2N1on5Qb3sTHRVYALAGaljo6Caq0RqGLBdezbJ1UYTgCQNDZWdzD5VMWC69hYx2BaA8CVOCdI6wA4hi7nVLIOwHTxymIxJQGAoMc8LSalfIWjgPL208opCYDpJosiYLCdxwgq6wAoEhbrWEltHQB2E4N17KbKOgDKnM5U9NiqAqYSOcuDFesAshgFbG/fFgCKsmOXvHkCoEpkVsmbNwCKRGaVvHkDoEpkNsnrAgCKRGaTvC4AoEpkFsnrCgCKRGaRvC4BwK4Fmcx9ASAA7GyGBIAAEABkALDrYzn0sH0oagrAv5zvG6feS8WGuVYF+qNgl4nkLQKApM7Xp17Qe75ZDt/v1+DwG66VBgAMe1Xn24+TxfTjaTv7fjuoHO5Bm8IDUM35wevd6ljH4w5tCwtAdcaH6bwRBBcAxEsdDGls50NHTwcXAMTvJ835NIdnCwUgPvxhZad2PnRUdcgbQKc/3vz7hvBX3kwBQIzCAIgrS6jxpgAghgCQKaBpXH+WxhiIHmcWQa6/y2Ot0xtvwm8EuZZBF82qEHLVrEnhskAoXeetbYeLYpkdiIiJld9+AeRtgsr42tCaAAAAAElFTkSuQmCC",
	"ok_d":     "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAYAAACqaXHeAAACj0lEQVR42u2aMUvDUBDHO7gIirrZqUUnp+gXsJ0cHKqbk7XgrPYDqHS3tYubirso7tXSyUFL6SwKrlYEVxGh9oZACGn77t7l5SXcwYEkL8e9X967+7/YVEpMTExMTExMLMAcx1l+ane6P79//XEO42B8UJzVXC6vEgPGUfJUif/x+fWNjq86eS+EoDjXN7d3Ks837pstCgB4TiU+5IEKjJm867pxtos7JUyOMF43P6sAvLy+vWNyhPGJAgC+t39QVskPxnHkFzoA1RrgLVizAxuVG9yHcZi4kdUA1S7g9cOj48qo3OA+Nia6C3ABwFRq7yrIZLLZoFhwHfv2SR2GEwAkjY11fnF5FRQLrmNjDYNpDABX4pwgjQPgWLqcW8k4AN3iFUYxJQGAoMN8XExK+3JXAeXtj2unJAC6hyyKgMFOHiOojAOgSFisYyW1cQDYQwzWsYcq4wAoezpU0WOqC+hK5DA/rBgHEMYqYHv7pgBQlB275I0SAFUis0reqAFQJDKr5I0aAFUis0leGwBQJDKb5LUBAFUis0heWwBQJDKL5LUJALYWhLL3BYAAMHMYEgACQACQATQemi2Wjx6mP4rqAugNVF+hsLGZMmG2dYHndqcbiuSNA4BRk59IT2Wn1xdLc7tOBRz+hmuJAdAbctiZXJnPp8/WWguPxX6Qwz0YE3sAQXt+ZmupPGzifoexsQUA1V5n8loQbADgb3WwpLGTdx29HWwA4L8/as+Pc3g2VgD8yx8qO3XyrqO6Q9QAqrXTuvcetDddABAjNgD8yhJ6vC4AiCEAZAsoGtePpTEGoseaIsj1c3msnVRrdfd/BJG2QRvNqBCy1YxJ4aRASNzkjR2H42KhfRARE0u+/QNM44BXW0Et4QAAAABJRU5ErkJggg==",
	"dot_ok":   "iVBORw0KGgoAAAANSUhEUgAAACAAAAAgCAYAAABzenr0AAAAmUlEQVR42mNgGAWjYBSQCHi9lBPE2x3Xy60Juq90NO4/CIPYIDGQHM0s5raTDUC2FBcGqQGpparlotXW8wlZjI5BegbMcqo5AhSU5FoOwxRFBzFxTkyaIDu1U2o5DJOVO0DZiloOAJk1IMFPUTRQy3IYHnoOGPAoGPBEOODZcMALokFRFA94ZTQoquNB0SAZFE2yUTAKhi0AAH7Bx39TX6TfAAAAAElFTkSuQmCC",
	"warn_l":   "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAYAAACqaXHeAAACg0lEQVR42u2aO04DMRCG89q8HxsIIRJCREgISnqElIYaDkCRA1CkoqHJDXIDOAItXY6QI3CEVNRBU6y0Wjm7nvHY613NSCOhtXc0/tb2/DapVMTExMTExMTEFFYPWvfD0/luPLs9ZDn0g/6qOI1md6ETA/pR8tSJH05v9uj4uoOPQ1DF6YcX3zrvD04utxQA8J5OfMgDFRgz+MhN4zQ7oyUmR+hvmp9XAEZn17+YHKF/qQCAt3rjlU5+0I8jP+sAdPeA+IZVrdXCtNygHfph4ua2B+hWgbh3+pN1Wm7Qjo2JrgJcADA7dXwW1OrBXBULnmO/PqnCcAKApLGxeqPZlyoWPMfGOgbTGQCuxDlBOgfAMXU5l5JzAKabl43NlAQAgh7zrJiU8hXNAsrXzyqnJACmhyyKgMEOHiOonAOgSFisYyW1cwDYQwzWsYcq5wAoa9qq6HFVBUwlss2LFecAbMwCtq/vCgBF2bFL3jwBUCUyq+TNGwBFIrNK3rwBUCUym+T1AQBFIrNJXh8AUCUyi+T1BQBFIrNIXp8AYPcCK2tfAAgAN4chASAABAAZAJz6WC49XF+KmgIIz2/2Qbv/UnFhvlWB4WS+syJ5iwAgbfBXk+r89aGx/HhursHhb3hWGgAw7VWDf7yrL37e29u/z95B5dAGfQoPQLXm356C1bGBJx36FhaA6o4PM3gjCD4ASJY6mNLYwUeOXg4+AEi2p635LId3CwUgOf1hZ6cOPnJUdcgbQHc43cTboLyZAoAYhQGQVJZQ400BQAwBIEtA07h+LI0xED3ebIJcP5fHWncw3UT/I8i1DPpoToWQr+ZMCpcFQukG7+w4XBSzdiEiJlZ++wdlZ9HifrI3rwAAAABJRU5ErkJggg==",
	"warn_d":   "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAYAAACqaXHeAAAD/UlEQVR4nOxaUXLTMBDVWo5NmGEIN0hvUG6QHIEbNMPwwRftCdqegPLFBwNtb9AbNDegN2huQBhmmsaJvMxOs1PiyIqkpI5M/eQPrS3J2qfd9Vp2JJ45GgIaAhoCGgIaAhoCnjEBMVd0yLJsPwd5LhD3+VwpAG4iVIMkSW74FGMym/UA4ZrlMiBgv91qDVm2heX4YwR8VxzfaAHWytOB+ECWBiCiT1w3IcLomOsusOzX0c0DuKLDfTZHrtviRRLDJuOggEE7kRcsr8MkUwcg8NzQxDi/lcn6TrzsBq7jAIhR2or3WF6H6Wx+iyi6LLvOL7ggSMpMZ+qQZROonYvyOlRDAMAVV22AiMeI2GFZB7pO7Vj2nUclBKDIv3DdEp37bG60gsV1I0k281jxV1/fLfMxxjRT1yiwx7IFxqjk23YbRnyCMZlgF6T66UIACBimieyzXKkF0JGraMB1S3SiWGlNfHG+s437V0YArSSAuHAMiAe02sXVRxQHLNuA7quzpEoJoCOfy1MybZZtEMn83CRblPHivmLnBNAqIKJTQKS4Qakup7yOcUTQ/cpW3zsIImIpo+20dcJ1HejxNZ2pW58A5hNI05bcA4DxVgkoi/S2eEhg8DPLNiASXFcfAI7SljxjORgCfFJYV9im1JXGgH9LjnC6pkkl4+/MAjyTI6eYwfLWCTAVF3JsN0pc4bKxsjMXoIMmScGN5W2AxrNVfucEeKbIWx1v5wT4pMg+KW+QMWCTtzuXt8egLcA3RXZNeYO2AN8U2SXlDdoCFmnrGMAvOaJ+PsoHZQG+KbLrLnKwFsAlz/GS60/RPngCqi7Nx1HTx9Gn8vPGAgKygMYFfFwgBADAMEdx2U7ji8oJmExnJ76bopsWoG11FIM0kVce3bdDAACYPko+GQEAcJPEUd8369saAbsoJuV/fU27SSJ7QvBXJBhlmRq++Tgd/RcEkNnrlP/zLe1JKY9RwGJf8fHpnKSxuPshh0qp01cfpsN6PwVQDIrK331vH0Yyvn5UfhV0jdpQWz5XOwIo2qdpvBTwSCGEyPrDCrUtIyF4AuhRVzR7F+UZ1If6slwbAop/jJHPc90Vur5BE0DmX4z2Jp9fB+pLY9SJgKW/Th8edZuhOEbQBCilfhfWcGn1/Ap2a0NAFSVoAqSUrwtO4bztvVpgZE9AwQfXFtf2GkTicQws/KhN6S3XfVEcw0gA/f5uTcLid3kWfbFIeuivjjHi8qdzyu1BoDcJ1Lf4flC7rS1KZii9ZdkFuZr3i+8FZhcIEKQAYH7Esi2oj+6lqHYE0PHy/eTMhQRqS31Yrj0BTAKZtCkm0DVqU6Z8LWOArmyyIfLsEdV8/g0BmxLwdwCv3+4tyql6nwAAAABJRU5ErkJggg==",
	"dot_warn": "iVBORw0KGgoAAAANSUhEUgAAACAAAAAgCAYAAABzenr0AAAAmUlEQVR42mNgGAWjYBSQCGKsWRJW5HCsv9bFdf/rPO7/IAxig8RAcjSz2NeIOQDZUlwYpAaklqqWz0xmn0/IYnQM0jNgllPNEaCgJNdyGKYoOoiJc2LSBNmpnVLLYZis3AHKVtRyAMisAQl+iqKBWpbD8NBzwIBHwYAnwgHPhgNeEA2KonjAK6NBUR0PigbJoGiSjYJRMGwBAIRNNLqebpZkAAAAAElFTkSuQmCC",
	"err_l":    "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAYAAACqaXHeAAACgUlEQVR42u2aS27CMBCGKZTS8ExaShFVUYSEuq3EtgsWHKDrrth2x7JLbsAReoQuegCOwBF6BI5ANYtIUWSIZzx2nGhGGqmKndH4i+357VKriYmJiYmJiYkprNFsvfbv40M0fjnlOfSD/qo41zftpU4M6EfJUyd+OJof0fF1B5+GoIrTDZ9+dN7v3T3vKQDgPZ34kAcqMGbwiZvGuQkGa0yO0N80P68ADB5mf5gcoX+lAIC3OtFGJz/ox5GfdQC6e0B6w7qq18NLuUE79MPELWwP0K0CaQ+6w+2l3KAdGxNdBbgAYHbq9CyoN5qxKhY8x359UoXhBABJY2N1BuNvVSx4jo11DqYzAFyJc4J0DoBj6nIuJecATDcvG5spCQAEPed5MSnlK5kFlK+fV05JAEwPWRQBgx08RlA5B0CRsFjHSmrnALCHGKxjD1XOAVDWtFXR46oKmEpkmxcrzgHYmAVsX98VAIqyY5e8RQKgSmRWyVs0AIpEZpW8RQOgSmQ2yesDAIpEZpO8PgCgSmQWyesLAIpEZpG8PgHA7gVW1r4AEABuDkMCQAAIADIAOPWxXHq4vhQ1BRA+zo/N2+57zYX5VgX6w/hgRfKWAcClwU+DIP6YTNZfs9kWHP6GZ5UBANNeNfi3KFr+Lhb742p1Ujm0QZ/SA1Ct+c/pdHNu4FmHvqUFoLrjwwzeCIIPALKlDqY0dvCJo5eDDwCy7ZfWfJ7Du6UCkJ3+sLNTB584qjoUDaDdH+3SbVDeTAFAjNIAyCpLqPGmACCGAJAloGlcP5bGGIgebzZBrp/LY63dG+2S/xEUWgZ9NKdCyFdzJoWrAqFyg3d2HC6LWbsQEROrvv0DFKmvSjvffBYAAAAASUVORK5CYII=",
	"err_d":    "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAYAAACqaXHeAAACi0lEQVR42u2aMUvDUBDHu3aza4e29AtU6Cq2Q+fqLKhdHdSODirdbe0HUHEXxcGtWjprKZ1FwdWK0FVEqL0hEEKavrt3eXkJd3Agyctx75f37v4vNpUSExMTExMTE/OxUqm0+jwcjX9+/2bLHMbBeL8465VKVSUGjKPkqRL/8+t7io6vOnk3BL84N7d39yrP9x77AwoAeE4lPuSBCoyZvOO6cbZ3dhuYHGG8bn5WAXh9e//A5AjjEwUAfP/gsKmSH4zjyC90AKo1wF2wVuYWlBvch3GYuJHVANUu4Pbjk9NWUG5wHxsT3QW4AGAqtXsV5POFgl8suI59+6QOwwkAksbGuri8uvaLBdexsRbBNAaAK3FOkMYBcCxdzq1kHIBu8QqjmJIAQNBFviwmpX05q4Dy9pe1UxIA3UMWRcBgJ48RVMYBUCQs1rGS2jgA7CEG69hDlXEAlD0dqugx1QV0JXKYH1aMAwhjFbC9fVMAKMqOXfJGCYAqkVklb9QAKBKZVfJGDYAqkdkkrw0AKBKZTfLaAIAqkVkkry0AKBKZRfLaBABbC0LZ+wJAAJg5DAkAASAAyAB6T/0By0cP0x9FdQFM5qqvXt/YTJkw27rAy3A0DkXyxgFA0ORz6XRhK5ttHBWLLXD4G64lBsBkwWFnLZOpPpTLg2mtNvNzuAdjYg/Ab8/v5XLNRRP3OoyNLQCo9jqT14JgAwBvq4MljZ284+jtYAMA7/2gPb/M4dlYAfAuf6js1Mk7juoOUQNod8677nvQ3nQBQIzYAPAqS+jxugAghgCQLaBoXD+WxhiIHmuKINfP5bF21u50nf8RRNoGbTSjQshWMyaFkwIhcZM3dhyOi4X2QURMLPn2D30QrNdLeYhSAAAAAElFTkSuQmCC",
	"dot_err":  "iVBORw0KGgoAAAANSUhEUgAAACAAAAAgCAYAAABzenr0AAAAmUlEQVR42mNgGAWjYBSQCKKkpBKW6Ouvv2htff+9i8t/EAaxQWIgOZpZ7C0qGoBsKS4MUgNSS1XLp2ppzSdkMToG6Rkwy6nmCFBQkms5DFMUHcTEOTFpguzUTqnlMExW7gBlK2o5AGTWgAQ/RdFALctheOg5YMCjYMAT4YBnwwEviAZFUTzgldGgqI4HRYNkUDTJRsEoGLYAAOo6BNatpI+lAAAAAElFTkSuQmCC",
	"act_l":    "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAYAAACqaXHeAAAChElEQVR42u2avU7DMBDHS0tb+pkUSqhAQEGqWBhgREiovAEvgFR2hu4sFS/QR+ARWNn6CH0EHqEba9ENkaLITXzni+NEd9JJKHZO519s39+mlYqYmJiYmJiYmMJq9eZd/2i8HoxutmkO/aC/Ks5+oz3ViQH9KHnqxPeDyQYdX3fwUQiqOF3/7Fvn/d7h+YoCAN7TiQ95oAJjBh+6aZxGy5thcoT+pvk5BcA7vv7F5Aj9SwUAvNkZzHXyg34c+WUOQHcPiG5Ye9Wqn5QbtEM/TNzc9gDdKhD1Vne4SMoN2rEx0VWACwBmp47OgmqtPlbFgufYr0+qMJwAIGlsrI43+lLFgufYWLtgWgPAlTgnSOsAOKYu51KyDsB088piMyUBgKC7PC0mpXyFs4Dy9dPKKQmA6SGLImCwg8cIKusAKBIW61hJbR0A9hCDdeyhyjoAyprOVPTYqgKmEjnLixXrALKYBWxf3xYAirJjl7x5AqBKZFbJmzcAikRmlbx5A6BKZDbJ6wIAikRmk7wuAKBKZBbJ6woAikRmkbwuAcDuBZmsfQEgAOwchgSAABAAZABw6mO59LB9KWoKwD+ZbOoH3ZeKDXOtCvSH43UmkrcIAJIG3/Qvx8H96+zi+WMBDn/Ds9IAgGmvGrx39TS9fftZPX7+bVUObdCn8ABUa/704X2+a+Bxh76FBaC648MM3giCCwDipQ6mNHbwoaOXgwsA4u1Jaz7N4d1CAYhPf9jZqYMPHVUd8gbQ7gfLaBuUN1MAEKMwAOLKEmq8KQCIIQBkCWga14+lMQaix5lNkOvn8lhr94Jl+D+CXMugi2ZVCLlq1qRwWSCUbvDWjsNFscwuRMTEym//8JrkitlkKrsAAAAASUVORK5CYII=",
	"act_d":    "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAYAAACqaXHeAAACjUlEQVR42u2avUoDQRDH01maysLCxF6IliIk8QWiLxCNvR/p/SDYmpgHULEXxVaiIbWGkFoUbI0IdiIixExxcBx3yc7s3N7eMQMDcrc3zP5ud+a/Z1IpMTExMTExMTEfy+Vyi4/dXv/n9284yWEcjPeLky8UiioxYBwlT5X47x+fX+j4qpN3Q/CLc3V9c6vyfOu+3aEAgOdU4kMeqMCYyTuuG6e8sVnB5AjjdfOzCsDzy+sbJkcYnygA4Du7e1WV/GAcR36hA1CtAe6ClR7ZuNzgPozDxI2sBqh2AbcfHB7VxuUG97Ex0V2ACwCmUrtXQSaTzfrFguvYt0/qMJwAIGlsrLPzi0u/WHAdGysIpjEAXIlzgjQOgGPpcm4l4wB0i1cYxZQEAIIG+aSYlPblrALK25/UTkkAdA9ZFAGDnTxGUBkHQJGwWMdKauMAsIcYrGMPVcYBUPZ0qKLHVBfQlchhflgxDiCMVcD29k0BoCg7dskbJQCqRGaVvFEDoEhkVskbNQCqRGaTvDYAoEhkNslrAwCqRGaRvLYAoEhkFslrEwBsLQhl7wsAAWDmMCQABIAAIANoPbQ7LB89TH8U1QUwGKm+UmltPWXCbOsCT91ePxTJGwcA4yY/lc5kZ5bKlbnV/Ro4/A3XEgNgEHDYmZ7PFxe27jorx99DP4d7MCb2APz2/OzydjVo4l6HsbEFANVeZ/JaEGwA4G11sKSxk3ccvR1sAOC9P27PT3J4NlYAvMsfKjt18o6jukPUAOqN06b7HrQ3XQAQIzYAvMoSerwuAIghAGQLKBrXj6UxBqLHmiLI9XN5rJ3UG03nfwSRtkEbzagQstWMSeGkQEjc5I0dh+NioX0QERNLvv0DWRDiF3AQvQUAAAAASUVORK5CYII=",
	"dot_act":  "iVBORw0KGgoAAAANSUhEUgAAACAAAAAgCAYAAABzenr0AAAAmUlEQVR42mNgGAWjYBSQCMQMYxM0IleuNym6ft+66dt/EAaxQWIgOZpZLKzpG4BsKS4MUgNSS1XLVQNnzidkMToG6Rkwy6nmCFBQkms5DFMUHcTEOTFpguzUTqnlMExW7gBlK2o5AGTWgAQ/RdFALctheOg5YMCjYMAT4YBnwwEviAZFUTzgldGgqI4HRYNkUDTJRsEoGLYAAJW5TobALC+1AAAAAElFTkSuQmCC",
}

var (
	trayAssetsOnce sync.Once
	trayPNGs       map[string][]byte
	menuDotMu      sync.Mutex
	menuDots       = map[string]*mygo.MenuIcon{}
)

func trayPNG(key string) []byte {
	trayAssetsOnce.Do(func() {
		trayPNGs = make(map[string][]byte, len(trayAssetB64))
		for k, v := range trayAssetB64 {
			trayPNGs[k], _ = base64.StdEncoding.DecodeString(v)
		}
	})
	return trayPNGs[key]
}

func trayIconForStatus(st traySnapshot, dark bool) ([]byte, bool) {
	tone := map[string]string{"failed": "err", "orphaned": "err", "starting": "warn", "stopping": "warn", "running": "ok"}[st.State]
	if st.ExitedCount > 0 {
		tone = "err"
	} else if tone == "" && st.hasActive() {
		tone = "act"
	}
	if tone == "" {
		return trayPNG("idle"), true
	}
	if dark {
		return trayPNG(tone + "_d"), false
	}
	return trayPNG(tone + "_l"), false
}

func trayMenuDot(tone string) *mygo.MenuIcon {
	menuDotMu.Lock()
	defer menuDotMu.Unlock()
	if icon, ok := menuDots[tone]; ok {
		return icon
	}
	if icon, err := mygo.NewMenuIcon(trayPNG("dot_"+tone), false); err == nil {
		menuDots[tone] = icon
		return icon
	}
	return nil
}

func clickFn(fn func()) func(*mygo.MenuItem, *mygo.Window) {
	if fn == nil {
		return nil
	}
	return func(*mygo.MenuItem, *mygo.Window) { fn() }
}

func dotItem(tone, label, sub, badge string, fn func()) *mygo.MenuItem {
	it := &mygo.MenuItem{Icon: trayMenuDot(tone), Label: label, Subtitle: sub, Disabled: fn == nil, Click: clickFn(fn)}
	if badge != "" {
		it.Badge, it.BadgeShape = badge, mygo.BadgeShapePill
	}
	return it
}

func addSep(items []*mygo.MenuItem) []*mygo.MenuItem {
	if len(items) > 0 {
		return append(items, mygo.Separator())
	}
	return items
}

func buildTrayMenu(status traySnapshot, svc *core.Service, opts TrayBridgeOptions, onShow, onQuit func()) *mygo.Menu {
	items, writeClip, openExt := make([]*mygo.MenuItem, 0, 8), opts.WriteClipboard, opts.OpenExternal
	if writeClip == nil {
		writeClip = mygo.Clipboard.WriteText
	}
	if openExt == nil {
		openExt = mygo.Shell.OpenExternal
	}
	if !status.hasActive() {
		items = append(items, &mygo.MenuItem{Label: l10n.TRf("tray.tooltip.idle", "app", l10n.TR("app.name")), Disabled: true})
	} else {
		if status.ExitedCount > 0 {
			badge := ""
			if status.ExitedCount > 1 {
				badge = strconv.Itoa(status.ExitedCount)
			}
			items = append(items, dotItem("err", l10n.TR("tray.exited.alert"), "", badge, opts.nav("services")))
		}
		for _, s := range status.Services {
			items = append(items, buildTrayServiceItem(s, svc, opts, writeClip, openExt))
		}
		if status.benchActive() > 0 || status.DownloadsActive > 0 {
			items = addSep(items)
			if status.benchActive() > 0 {
				items = append(items, dotItem("act", l10n.TR("tray.benchmarks.label"), trayBenchSub(status), strconv.Itoa(status.benchActive()), opts.nav("benchmarks")))
			}
			if status.DownloadsActive > 0 {
				sub := l10n.TRf("tray.downloads.active_count", "count", status.DownloadsActive)
				if status.DownloadsActive == 1 && strings.TrimSpace(status.DownloadPrimaryName) != "" {
					sub = trayMiddleTruncate(status.DownloadPrimaryName, trayMenuMaxRunes)
				}
				badge := strconv.Itoa(status.DownloadsActive)
				if status.DownloadsProgress >= 0 {
					badge = fmt.Sprintf("%d%%", status.DownloadsProgress)
				}
				items = append(items, dotItem("act", l10n.TR("tray.downloads.label"), sub, badge, opts.nav("models")))
			}
		}
		if len(status.Tunnels) > 0 {
			items = addSep(items)
			for _, tun := range status.Tunnels {
				var sub []*mygo.MenuItem
				if u := tun.LocalURL; u != "" {
					sub = append(sub, &mygo.MenuItem{Label: l10n.TRf("nodes.tray.copy", "url", u), Click: clickFn(func() { writeClip(u) })})
				}
				if svc != nil {
					id := tun.TunnelID
					sub = append(sub, &mygo.MenuItem{Label: l10n.TR("nodes.tray.close_mapping"), Click: clickFn(func() { _ = svc.CloseNodeTunnel(id) })})
				}
				items = append(items, &mygo.MenuItem{Icon: trayMenuDot("act"), Label: trayTunnelLabel(tun), Subtitle: tun.LocalURL, Disabled: len(sub) == 0, Submenu: sub})
			}
		}
	}
	return mygo.NewMenu(append(items, mygo.Separator(),
		&mygo.MenuItem{Label: l10n.TR("tray.show_window"), Click: clickFn(onShow)},
		&mygo.MenuItem{Label: l10n.TR("tray.quit"), Click: clickFn(onQuit)}))
}

func buildTrayServiceItem(s trayServiceItem, svc *core.Service, opts TrayBridgeOptions, writeClip func(string), openExt func(string) error) *mygo.MenuItem {
	tone := firstNonEmpty(map[string]string{"running": "ok", "starting": "warn", "stopping": "warn", "failed": "err", "orphaned": "err"}[s.State], "act")
	var parts []string
	if e := strings.TrimSpace(s.EngineName); e != "" {
		parts = append(parts, e)
	}
	parts = append(parts, trayStateLabel(s.State))
	if s.LANAccess {
		parts = append(parts, l10n.TR("tray.service.lan"))
	}
	item := &mygo.MenuItem{Icon: trayMenuDot(tone), Label: firstNonEmpty(trayMiddleTruncate(s.ModelName, trayMenuMaxRunes), l10n.TR("app.name")), Subtitle: strings.Join(parts, " · ")}
	if s.Port > 0 {
		item.Badge, item.BadgeShape = fmt.Sprintf(":%d", s.Port), mygo.BadgeShapePill
	}
	var sub []*mygo.MenuItem
	if u := s.CopyEndpoint; u != "" {
		sub = append(sub, &mygo.MenuItem{Label: l10n.TR("tray.service.copy_endpoint"), Click: clickFn(func() { writeClip(u) })})
	}
	if u := s.WebUIURL; u != "" {
		sub = append(sub, &mygo.MenuItem{Label: l10n.TR("tray.service.open_webui"), Click: clickFn(func() { go func() { _ = openExt(u) }() })})
	}
	if opts.OnNavigate != nil {
		sub = append(sub, &mygo.MenuItem{Label: l10n.TR("tray.service.view"), Click: clickFn(opts.nav("services"))})
	}
	sub = addSep(sub)
	canStop := s.CanStop && svc != nil
	var stopClick func(*mygo.MenuItem, *mygo.Window)
	if canStop {
		id, st := s.ServiceID, s.State
		stopClick = clickFn(func() {
			go func() {
				if st == "orphaned" {
					if id != "" {
						_, _ = svc.StopOrphanService(id)
					} else {
						_, _ = svc.StopOrphanEngine()
					}
				} else if id != "" {
					_, _ = svc.StopManagedService(id)
				} else {
					_, _ = svc.StopEngine()
				}
			}()
		})
	}
	item.Submenu = append(sub, &mygo.MenuItem{Label: l10n.TR("tray.service.stop"), Disabled: !canStop, Click: stopClick})
	return item
}

func trayTunnelLabel(t trayTunnelItem) string {
	if m, n := strings.TrimSpace(t.ModelName), strings.TrimSpace(t.NodeName); m != "" && n != "" {
		return l10n.TRf("nodes.tray.label_with_node", "model", trayMiddleTruncate(m, 24), "node", trayMiddleTruncate(n, 16))
	}
	return firstNonEmpty(trayMiddleTruncate(t.ModelName, trayMenuMaxRunes), trayMiddleTruncate(t.NodeName, trayMenuMaxRunes), t.LocalURL)
}

func trayBenchSub(s traySnapshot) string {
	if s.BenchQueued > 0 {
		return l10n.TRf("tray.benchmarks.running_queued", "running", s.BenchRunning, "queued", s.BenchQueued)
	}
	return l10n.TRf("tray.benchmarks.running", "running", s.BenchRunning)
}

func trayStateLabel(state string) string {
	if state == "" || state == "idle" {
		return l10n.TR("tray.state.idle")
	}
	return l10n.TR("common.state." + state)
}

func trayMiddleTruncate(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) == 0 || maxRunes <= 2 || len(r) <= maxRunes {
		return s
	}
	tail := max(1, ((maxRunes-1)*55+50)/100)
	head := max(1, maxRunes-1-tail)
	return strings.TrimRightFunc(string(r[:head]), unicode.IsSpace) + "…" + strings.TrimLeftFunc(string(r[len(r)-tail:]), unicode.IsSpace)
}

func trayUTF16Len(s string) (n int) {
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return
}

func trayToolTip(st traySnapshot) string {
	app := l10n.TR("app.name")
	if !st.hasActive() {
		return l10n.TRf("tray.tooltip.idle", "app", app)
	}
	primary := app
	switch {
	case len(st.Services) == 1:
		s := st.Services[0]
		m := trayMiddleTruncate(firstNonEmpty(s.ModelName, app), 28)
		primary = l10n.TRf("tray.tooltip.single_no_port", "app", app, "state", trayStateLabel(s.State), "model", m)
		if s.Port > 0 {
			primary = l10n.TRf("tray.tooltip.single", "app", app, "state", trayStateLabel(s.State), "model", m, "port", fmt.Sprintf(":%d", s.Port))
		}
	case len(st.Services) > 1 || (st.State != "" && st.State != "idle"):
		primary = l10n.TRf("tray.tooltip.state_only", "app", app, "state", trayStateLabel(st.State))
		if st.ActiveCount > 0 {
			primary = l10n.TRf("tray.tooltip.multiple", "app", app, "state", trayStateLabel(st.State), "count", st.ActiveCount)
		}
	case st.ExitedCount > 0:
		primary = l10n.TRf("tray.tooltip.exited", "app", app, "count", st.ExitedCount)
	}
	lines := []string{primary}
	if st.ExitedCount > 0 && len(st.Services) > 0 {
		lines = append(lines, l10n.TRf("tray.tooltip.exited_line", "count", st.ExitedCount))
	}
	if st.benchActive() > 0 {
		lines = append(lines, l10n.TRf("tray.tooltip.benchmarks", "summary", trayBenchSub(st)))
	}
	if st.DownloadsActive > 0 {
		if st.DownloadsProgress >= 0 {
			lines = append(lines, l10n.TRf("tray.tooltip.downloads_pct", "count", st.DownloadsActive, "pct", st.DownloadsProgress))
		} else {
			lines = append(lines, l10n.TRf("tray.tooltip.downloads", "count", st.DownloadsActive))
		}
	}
	for _, tun := range st.Tunnels {
		lines = append(lines, fmt.Sprintf("%s %s", trayTunnelLabel(tun), tun.LocalURL))
	}
	out := strings.Join(lines, "\n")
	if trayUTF16Len(out) <= trayTooltipMaxUTF16 {
		return out
	}
	for r, n := []rune(out), len([]rune(out))-1; n > 0; n-- {
		if cand := strings.TrimRightFunc(string(r[:n]), unicode.IsSpace) + "…"; trayUTF16Len(cand) <= trayTooltipMaxUTF16 {
			return cand
		}
	}
	return "…"
}
