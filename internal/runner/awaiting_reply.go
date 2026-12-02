package runner

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const awaitingReplyTailLines = 3

var (
	inlineThinkClosedRe   = regexp.MustCompile(`(?is)<think(?:ing)?>.*?</think(?:ing)?>`)
	inlineThinkUnclosedRe = regexp.MustCompile(`(?is)<think(?:ing)?>.*$`)
	markdownRuleLineRe    = regexp.MustCompile(`^[\s\-*_—─━=]{3,}$`)
	markdownBulletLeadRe  = regexp.MustCompile(`^\s*(?:>+\s*)*(?:#{1,6}\s+)?(?:(?:[-*•+]\s+(?:\[[ xX]\]\s+)?)|(?:\d+[.)、]\s+))?`)
	markdownLinkRe        = regexp.MustCompile(`!?\[([^\]\n]+)\]\([^)\s]+\)`)
	trailingClauseSepRe   = regexp.MustCompile(`(?i)(?:[，,、—–\-/]\s*(?:(?:或者|或|另外|此外|同时|同時|以及|并|並|并且|並且|or|and)\s*)?|\s+(?:or|and)\s*)$`)
	multiSpaceRe          = regexp.MustCompile(`\s+`)

	// Generic polite closings and open-ended greetings that must never turn a
	// finished or freshly greeted session into "awaiting confirmation".
	awaitingReplyPoliteClausePatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?:如果|若|如)(?:你|您)?(?:还|還)?有(?:其他|其它|别的|別的|任何|更多|什么|什麼)?(?:问题|問題|需求|需要|疑问|疑問|想法|建议|建議)`),
		regexp.MustCompile(`(?:有|如)(?:任何|其他|其它|进一步|進一步)?(?:问题|問題|需要|需求|调整|調整|修改)(?:请|請)?(?:随时|隨時)?(?:告诉|告訴|告知|联系|聯繫|说|說|问|問)`),
		regexp.MustCompile(`(?:还有什么|還有什麼|还有没有|還有沒有|有什么|有什麼)(?:其他|其它|别的|別的)?(?:我)?(?:可以|能)(?:帮|幫)(?:你|您)`),
		regexp.MustCompile(`(?:有什么|有什麼)(?:需要)?(?:帮忙|幫忙)(?:的)?(?:吗|嗎)?[？?]?$`),
		regexp.MustCompile(`(?:^|[！!，,。；;\s])(?:需要|要)(?:我)?(?:帮你|幫你|帮您|幫您|帮忙|幫忙)(?:做|干|幹)?(?:什么|什麼)(?:吗|嗎)?[？?]?$`),
		regexp.MustCompile(`(?:希望|祝)(?:这对|這對|对|對)?(?:你|您)?(?:有帮助|有幫助|使用愉快|顺利|順利)`),
		regexp.MustCompile(`(?i)\b(?:let\s+me\s+know|feel\s+free\s+to\s+(?:ask|reach\s+out)|just\s+(?:ask|say|tell\s+me))\s+if\s+(?:you\s+)?(?:need|have|want|would\s+like)\s+(?:anything\s+else|any\s+(?:other|further|more)?\s*(?:questions?|help|changes?|adjustments?))\b`),
		regexp.MustCompile(`(?i)\bif\s+you\s+(?:need|have|want|would\s+like)\s+(?:anything\s+else|any\s+(?:other|further|more)?\s*(?:questions?|help|changes?|adjustments?))\b.{0,40}\b(?:let\s+me\s+know|feel\s+free|just\s+ask|happy\s+to\s+help)\b`),
		regexp.MustCompile(`(?i)\b(?:is\s+there\s+anything\s+else\s+i\s+can\s+help|how\s+(?:can|may)\s+i\s+(?:help|assist)(?:\s+you)?|what\s+can\s+i\s+(?:help\s+you\s+with|do\s+for\s+you)|hope\s+this\s+helps|happy\s+to\s+help\s+if\s+you\s+need)\b`),
		regexp.MustCompile(`(?:他に|ほかに)(?:ご質問|ご要望|何か|お手伝いできること)|お気軽にお知らせください|お役に立てれば幸い`),
		regexp.MustCompile(`추가로\s*(?:필요한|궁금한)|더\s*궁금한\s*점이\s*있으|도움이\s*되었으면`),
		regexp.MustCompile(`(?i)(?:avísame|dime)\s+si\s+necesitas\s+algo\s+más|n['’]hésitez\s+pas\s+si\s+vous\s+avez\s+d['’]autres\s+questions|lass\s+(?:es\s+)?mich\s+wissen,\s*wenn\s+du\s+noch\s+etwas\s+brauchst|me\s+avise\s+se\s+precisar\s+de\s+mais\s+alguma\s+coisa`),
	}

	// Standalone Chinese "tell me anytime" tail. Kept separate so explicit
	// proposal/direction expectation prompts ("如果这个方向符合你的预期，请随时告诉我")
	// still register as awaiting confirmation while generic polite endings
	// ("修改已完成，需要再改的话随时告诉我") remain suppressed.
	awaitingReplyPoliteAnytimePattern = regexp.MustCompile(`(?:欢迎|歡迎)?(?:随时|隨時)(?:告诉|告訴|告知|联系|聯繫|提问|提問|找我|说|說)`)

	// Code/narrative descriptions that talk ABOUT checking or confirming rather
	// than asking the user to confirm.
	awaitingReplyLogicNarrativePatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?:判断|判斷|检查|檢查|决定|決定|控制|校验|校驗|验证|驗證|测试|測試|用于|用於|用来|用來)(?:是否|能否|确认|確認)`),
		regexp.MustCompile(`(?:才能|方可|以便|用以|无法|無法|难以|難以|不能)(?:可靠)?(?:确认|確認)`),
		regexp.MustCompile(`(?i)\b(?:checks?|decides?|determines?|verif(?:y|ies)|validates?)\s+whether\b`),
	}

	// Past-tense statements that report a confirmation already happened.
	awaitingReplyPastNarrativePatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?:已|已经|已經|经|經|均已)(?:确认|確認|核对|核對)`),
		regexp.MustCompile(`(?:确认|確認|核对|核對|对齐|對齊)(?:过|過|完毕|完畢|完成)`),
		regexp.MustCompile(`(?i)\bi(?:'ve|\s+have)?\s+(?:already\s+)?confirmed\b`),
		regexp.MustCompile(`確認(?:しました|済み)|확인(?:했습니다|하였|완료)`),
	}

	// Explicit proposal / direction expectation-alignment cues (e.g.
	// "如果这个方向符合你的预期，...", "If this direction aligns with your expectations, ...").
	awaitingReplyProposalExpectationPatterns = []*regexp.Regexp{
		// Chinese (Simplified & Traditional): conditional proposal/direction matches user's expectations
		regexp.MustCompile(`(?:(?:如果|若|要是|如)(?:你|您)?(?:觉得|覺得|认为|認為|看)?[^，,。；;？！?!]{0,16}(?:方向|方案|思路|设计|設計|计划|計劃|规划|規劃|策略|做法|建议|建議|架构|架構|结构|結構|拆解|拆分|安排|方式|路线|路線|范围|範圍|理解|改动|改動|调整|調整|重构|重構|改造)|(?:方向|方案|思路|设计|設計|计划|計劃|规划|規劃|策略|做法|建议|建議|架构|架構|结构|結構|拆解|拆分|安排|方式|路线|路線|范围|範圍|理解|改动|改動|调整|調整|重构|重構|改造)(?:如果|若|要是))[^，,。；;？！?!不未没沒]{0,8}(?:(?:符合|贴合|貼合|契合|满足|滿足)(?:你|您)(?:的)?(?:预期|預期|想法|需求|意图|意圖)|(?:和|与|與|跟)(?:你|您)(?:的)?(?:预期|預期|想法|所想|想的)(?:一致|一样|一樣|吻合|相符))`),
		regexp.MustCompile(`(?:(?:如果|若|要是|如)(?:你|您)?(?:觉得|覺得|认为|認為|看)?[^，,。；;？！?!不未没沒]{0,16}(?:(?:这个|這個|这套|這套|上述|以上|此|这样|這樣)[^，,。；;？！?!不未没沒]{0,10}(?:符合|贴合|貼合|契合|满足|滿足)(?:你|您)?(?:的)?(?:预期|預期|想法|意图|意圖)|(?:符合|贴合|貼合|契合|满足|滿足)(?:你|您)(?:的)?(?:预期|預期|想法|意图|意圖))|(?:这个|這個|这套|這套|上述|以上|此)[^，,。；;？！?!不未没沒]{0,8}(?:如果|若|要是)[^，,。；;？！?!不未没沒]{0,8}(?:符合|贴合|貼合|契合|满足|滿足)(?:你|您)?(?:的)?(?:预期|預期|想法|意图|意圖))[^。；;？！?!]{0,12}(?:我就|我可以|我会|我會|我先|我直接|我马上|我馬上|我立刻|我下一步|我这就|我這就|我们|我們|请|請|告诉|告訴|告知|说一声|說一聲|回复|回覆)`),
		// Chinese: direct expectation-alignment question
		regexp.MustCompile(`(?:^|[，,。；;：:\s])[^，,。；;？！?!不未没沒]{0,24}(?:(?:是否)?(?:符合|贴合|貼合|契合|满足|滿足)(?:你|您)(?:的)?(?:预期|預期|想法|意图|意圖)(?:吗|嗎)?[？?]|(?:(?:是否)?(?:符合|贴合|貼合|契合|满足|滿足)(?:你|您)?(?:的)?(?:预期|預期|想法|意图|意圖)|(?:和|与|與|跟)(?:你|您)(?:的)?(?:预期|預期|想法|所想|想的)(?:一致|一样|一樣|吻合|相符))(?:吗|嗎))`),
		regexp.MustCompile(`(?:你|您)(?:看|觉得|覺得)[^，,。；;？！?!不未没沒]{0,16}(?:是否)?(?:符合|贴合|貼合|契合|满足|滿足)(?:你|您)?(?:的)?(?:预期|預期)[？?]`),

		// English
		regexp.MustCompile(`(?i)\bif\s+(?:this|that|the)\s+(?:direction|approach|plan|design|proposal|strategy|outline|architecture|structure|scope|idea)\s+(?:aligns?\s+with|matches?|meets?|fits?)\s+(?:your\s+expectations|what\s+you(?:'re|\s+are|\s+have|\s+had)?\s+(?:looking\s+for|in\s+mind|expecting))\b`),
		regexp.MustCompile(`(?i)\bif\s+(?:(?:this|that|the)\s+(?:direction|approach|plan|design|proposal|strategy|outline|architecture|structure|scope|idea)|this|that)\s+(?:(?:aligns?\s+with|matches?|meets?)\s+(?:your\s+expectations|what\s+you(?:\s+have|\s+had)?\s+in\s+mind)|(?:looks?|sounds?)\s+good(?:\s+to\s+you)?|works?\s+for\s+you|makes?\s+sense(?:\s+to\s+you)?)\b.{0,30}\b(?:i(?:'ll|\s+will|\s+can)|we\s+can|let\s+me\s+know|reply|just\s+say|say\s+the\s+word)\b`),
		regexp.MustCompile(`(?i)\bif\s+you(?:'re|\s+are)\s+(?:happy|okay|ok|good|aligned)\s+with\s+(?:(?:this|that|the)\s+(?:direction|approach|plan|design|proposal|strategy|idea)|this|that)\b.{0,30}\b(?:i(?:'ll|\s+will|\s+can)|we\s+can|let\s+me\s+know)\b`),
		regexp.MustCompile(`(?i)\bif\s+you\s+agree\s+with\s+(?:(?:this|that|the)\s+(?:direction|approach|plan|design|proposal|strategy|idea)|this|that)\b`),
		regexp.MustCompile(`(?i)\bdoes\s+(?:(?:this|that|the)\s+(?:direction|approach|plan|design|proposal|strategy|idea)|this|that)\s+(?:align\s+with\s+(?:your\s+expectations|what\s+you(?:'re|\s+are|\s+have|\s+had)?\s+(?:looking\s+for|in\s+mind))|match\s+(?:your\s+expectations|what\s+you(?:\s+have|\s+had)?\s+in\s+mind)|meet\s+your\s+expectations|(?:look|sound)\s+good(?:\s+to\s+you)?|work\s+for\s+you)\??\s*$`),
		regexp.MustCompile(`(?i)\blet\s+me\s+know\s+if\s+(?:this|that|the)\s+(?:direction|approach|plan|design|proposal|strategy|idea)\s+(?:aligns?\s+with\s+your\s+expectations|matches?\s+(?:your\s+expectations|what\s+you(?:\s+have|\s+had)?\s+in\s+mind)|(?:looks?|sounds?)\s+good|works?\s+for\s+you)\b`),

		// Japanese, Korean, Spanish, French, German, Portuguese, Russian
		regexp.MustCompile(`(?:この|上記|こちら)(?:の)?(?:方向性?|方針|案|設計|計画|アプローチ)(?:で|が)(?:問題なければ|よろしければ|大丈夫であれば|ご期待に沿う|期待通り(?:であれば|なら)|よろしいでしょうか|よいでしょうか|いいでしょうか|問題ないでしょうか)`),
		regexp.MustCompile(`(?:이|위|해당)\s*(?:방향|방안|계획|설계|접근)(?:이|으로)?\s*(?:기대(?:하신|에\s*부합|와\s*맞)|문제\s*없(?:으시면|으면|다면)|괜찮(?:으시면|으신가요|을까요)|맞다면|좋으시면)`),
		regexp.MustCompile(`(?i)(?:si\s+(?:esta\s+dirección|este\s+(?:enfoque|plan|diseño))\s+(?:coincide\s+con\s+(?:tus|sus)\s+expectativas|te\s+parece\s+bien|le\s+parece\s+bien)|¿?(?:esta\s+dirección|este\s+(?:enfoque|plan))\s+(?:coincide\s+con\s+(?:tus|sus)\s+expectativas|te\s+parece\s+bien)\?)`),
		regexp.MustCompile(`(?i)(?:si\s+(?:cette\s+(?:direction|approche)|ce\s+plan)\s+(?:correspond\s+à\s+(?:vos|tes)\s+attentes|vous\s+convient|te\s+convient)|(?:cette\s+(?:direction|approche)|ce\s+plan)\s+(?:correspond(?:-elle|-il)?\s+à\s+(?:vos|tes)\s+attentes|vous\s+convient(?:-elle|-il)?)\s*\?)`),
		regexp.MustCompile(`(?i)(?:(?:wenn|falls)\s+(?:diese\s+richtung|dieser\s+(?:ansatz|plan))\s+(?:(?:deinen|ihren)\s+erwartungen\s+entspricht|für\s+(?:dich|sie)\s+passt)|entspricht\s+(?:diese\s+richtung|dieser\s+(?:ansatz|plan))\s+(?:deinen|ihren)\s+erwartungen\?)`),
		regexp.MustCompile(`(?i)(?:se\s+(?:ess[ae]|est[ae])\s+(?:direção|abordagem|plano)\s+(?:estiver\s+de\s+acordo\s+com\s+(?:suas|as\s+suas)\s+expectativas|atender\s+às\s+suas\s+expectativas|fizer\s+sentido\s+para\s+você)|(?:ess[ae]|est[ae])\s+(?:direção|abordagem|plano)\s+(?:está\s+de\s+acordo\s+com\s+(?:suas|as\s+suas)\s+expectativas|faz\s+sentido\s+para\s+você)\?)`),
		regexp.MustCompile(`(?i)(?:если\s+(?:это\s+направление|этот\s+(?:подход|план))\s+(?:соответствует\s+вашим\s+ожиданиям|вам\s+подходит)|(?:это\s+направление|этот\s+(?:подход|план))\s+(?:соответствует\s+вашим\s+ожиданиям|вам\s+подходит)\?)`),
	}

	// Multilingual explicit confirmation / follow-up decision cues.
	awaitingReplyConfirmPatterns = []*regexp.Regexp{
		// Chinese (Simplified & Traditional): explicit confirm / approve / wait directives
		regexp.MustCompile(`(?:请|請|烦请|煩請|麻烦|麻煩|需要你|需要您|需你|需您|请你|請你|请您|請您|待你|待您|先)(?:再|明确|明確)?(?:确认|確認|核对|核對|拍板|定夺|定奪|批准)`),
		regexp.MustCompile(`(?:请|請|需要你|需要您|需你|需您)(?:明确|明確)(?:授权|授權|同意|指示|告知|回复|回覆|说明|說明)`),
		regexp.MustCompile(`(?:先|想先)(?:跟|和|向|与|與)(?:你|您)(?:确认|確認|核对|核對|对齐|對齊)`),
		regexp.MustCompile(`(?:(?:等待|等你|等您)|(?:^|[，,。；;：:（(\s])待)(?:你的|您的|你|您)?(?:确认|確認|回复|回覆|反馈|反饋|决定|決定|选择|選擇|拍板|指示|批准|同意|点头|點頭|定夺|定奪|放行)`),
		regexp.MustCompile(`(?:等你|等您)(?:的)?(?:意见|意見|答复|答覆)`),
		regexp.MustCompile(`(?:确认|確認)(?:一下|好|(?:这|這|以下|上述)(?:几|幾|两|兩|三|\d+)(?:个|個)?(?:点|點|项|項|问题|問題|细节|細節)|后(?:我|再|开始|開始|继续|繼續|执行|執行|修改|改动|改動|实施|實施|推进|推進)|後(?:我|再|開始|繼續|執行|修改|改動|實施|推進)|无误后|無誤後|没问题后|沒問題後|没问题再|沒問題再|没问题的话|沒問題的話|是否|能否|要不要)`),
		// Chinese: explicit reply keyword / choice token trigger (bounded to avoid UI "输入框" / "回复里" false positives)
		regexp.MustCompile(`(?:^|[，,。；;：:\s]|直接|请|請|你|您|后|後)(?:回复|回覆|回一句|回个|回個)(?:一声|一聲|我)?(?:\s*[「『“"‘'][^」』”"’'\n]{1,20}[」』”"’']|\s*(?:确认|確認|继续|繼續|同意|执行|執行|好的|开始|開始|数字|數字|编号|編號|选项|選項|方案)|\s+[AaBb123](?:$|[，,。；;：:\s或/和与與]))`),
		regexp.MustCompile(`(?:告诉|告訴|告知)(?:我)\s*[「『“"][^」』”"\n]{1,12}[」』”"]`),
		// Chinese: explicit prerequisite handoff waiting for user completion or missing input
		regexp.MustCompile(`(?:授权|授權|登录|登錄|配置|保存|放行|安装|安裝)(?:好|完|完成|成功)(?:之)?(?:后|後)(?:再)?(?:告诉|告訴|告知|通知|回复|回覆)(?:我)?`),
		regexp.MustCompile(`(?:请|請)(?:授予|授权|授權|放行)[^。；;]{0,24}(?:后|後)(?:我)?(?:再)?(?:继续|繼續|开始|開始|提交|执行|執行|处理|處理)`),
		regexp.MustCompile(`(?:无法确定|無法確定|不确定|不確定)[^。；;]{0,20}(?:请|請)?(?:告诉|告訴|告知|确认|確認|指定|提供)`),
		regexp.MustCompile(`(?:请|請)(?:提供|给出|給出|发我|發我|贴出|貼出)[^。；;]{1,36}(?:才能|再|后我|後我|我就)(?:继续|繼續|开始|開始|处理|處理|核验|核驗|执行|執行|推进|推進|分析)`),
		regexp.MustCompile(`(?:告诉|告訴|告知)(?:我)?(?:你|您)?(?:想先|要|打算|希望|准备|準備)?(?:改|做|选|選|用|修|处理|處理|推进|推進)?(?:哪[个個种種一项項块塊步边邊]|具体|具體).{0,16}(?:我就|我可以|我再|我直接|我立即|即可)`),
		regexp.MustCompile(`(?:告诉|告訴|告知)我(?:用|选|選|改|做|走|留|删|刪|修)哪[边邊个個种種一项項条條步]`),
		// Chinese: direct action-offer questions ("要我/需要我/要不要我...吗？", "需要顺便/把...吗？")
		regexp.MustCompile(`(?:^|[，,。；;：:\s]|或者|或)(?:请问|請問)?(?:你|您)?(?:现在|現在|这边|這邊|是)?(?:要不要我|需要我|要我|希望我|想让我|想讓我|要不我)[^。；;？！?!]{1,120}(?:吗|嗎)?[？?]`),
		regexp.MustCompile(`(?:^|[，,。；;：:\s])(?:请问|請問)?(?:是否|要不要|需要)(?:现在|現在|顺便|順便|顺手|順手|直接|先|一起|一并|一併|帮|幫|把|真机|真機)[^。；;？！?!]{1,80}(?:吗|嗎)[？?]`),
		regexp.MustCompile(`(?:如果|若)(?:你|您)(?:愿意|願意|想|希望|方便)[^。；;？！?!]{0,24}(?:我可以|我就|我们可以|我們可以)[^。；;？！?!]{1,90}[？?]`),
		regexp.MustCompile(`(?:^|[，,。；;：:\s])(?:请问|請問)?(?:是否|要不要|可否|能否|需要我|要我).{0,18}(?:继续|繼續|开始|開始|执行|執行|动手|動手|实施|實施|修改|改动|改動|应用|應用|落地|推进|推進|提交|发布|發布|部署|推送|覆盖|覆蓋|删除|刪除|切换|切換|采用|採用|按此|按这个|按這個|按上面|按以上)`),
		// Chinese: conditional consent / go-ahead
		regexp.MustCompile(`(?:同意|认可|認可|确认|確認|没问题|沒問題|可行|可以)(?:的话|的話|后|後|我就|就|即可).{0,12}(?:继续|繼續|开始|開始|执行|執行|动手|動手|修改|改动|改動|实施|實施|推进|推進|落地)`),
		regexp.MustCompile(`(?:如果|若|要是|如)(?:你|您)?(?:觉得|覺得|认为|認為|看)?[^，,。；;？！?!]{0,18}(?:同意|认可|認可|确认|確認|没问题|沒問題|没意见|沒意見|无异议|無異議|没有异议|沒有異議|可行|合适|合適|不错|不錯|对路|對路|(?i:\bok\b))[^。；;？！?!]{0,14}(?:我就|我可以|我会|我會|我先|我直接|我马上|我馬上|我立刻|我下一步|我这就|我這就|我们|我們|请|請|告诉|告訴|告知|说一声|說一聲|回复|回覆).{0,18}(?:继续|繼續|开始|開始|执行|執行|动手|動手|修改|改动|改動|实施|實施|实现|實現|推进|推進|落地|处理|處理|编写|編寫|写代码|寫代碼|改造|重构|重構|按这个|按這個|按此|提交|发布|發布|部署|告诉|告訴|告知|说一声|說一聲|回复|回覆|就行|即可)`),
		// Chinese: direct evaluation, choice, and disambiguation questions
		regexp.MustCompile(`(?:你|您)(?:看|觉得|覺得)[^，,。；;？！?!]{0,42}(?:(?:可以吗|可以嗎|可以不|行吗|行嗎|行不行|合适吗|合適嗎|妥当吗|妥當嗎|可行吗|可行嗎|能接受吗|能接受嗎|接受吗|接受嗎|没问题吗|沒問題嗎|没问题吧|沒問題吧|(?i:\bok\s*(?:吗|嗎)))[？?]?|(?:怎么样|怎麼樣|如何)(?:[？?]|$))`),
		regexp.MustCompile(`(?:这个|這個|这套|這套|以上|上述|这样|這樣).{0,8}(?:方向|方案|思路|设计|設計|计划|計劃|规划|規劃|做法|改动|改動|调整|調整|拆分|安排)(?:(?:可以吗|可以嗎|行吗|行嗎|行不行|合适吗|合適嗎|可行吗|可行嗎|没问题吗|沒問題嗎|没问题吧|沒問題吧|(?i:\bok\s*(?:吗|嗎)))[？?]?|(?:怎么样|怎麼樣|如何)(?:[？?]|$))`),
		regexp.MustCompile(`(?:你|您)(?:看|想|希望|打算|准备|準備|倾向|傾向|更倾向|更傾向|偏好|选择|選擇|觉得|覺得).{0,12}(?:选|選|用|走|采用|採用)?(?:哪[个個种種一项項块塊步条條边邊]|方案|选项|選項|路线|路線)`),
		regexp.MustCompile(`(?:^|[，,。；;：:\s])(?:请问|請問)?(?:你|您)?(?:这次|這次|接下来|接下來)?(?:需要|要|想|想先|希望|准备|準備|打算|倾向|傾向|更倾向|更傾向|选|選|用|做|走|采用|採用|继续|繼續).{0,8}(?:哪[个個种種一项項块塊步条條边邊]|路线\s*[AB12]|路線\s*[AB12])[^。；;？！?!]{0,50}[？?]`),
		regexp.MustCompile(`(?:请问|請問)?(?:你|您)(?:希望|想|打算|准备|準備|看)?(?:接下来|接下來)?(?:如何|怎么|怎麼)(?:处理|處理|推进|推進|做|走|安排|继续|繼續|选|選)[？?]`),
		regexp.MustCompile(`(?:请问|請問)(?:希望|需要|要我)?(?:如何|怎么|怎麼)(?:处理|處理|推进|推進|做|走|继续|繼續)[？?]`),
		regexp.MustCompile(`(?:请问|請問)?(?:你|您)(?:说的|說的|指的|刚才说的|剛才說的).{0,16}(?:是指|是).{1,60}(?:吗|嗎|还是|還是)[？?]?`),
		regexp.MustCompile(`(?:请问|請問)(?:你|您)(?:说的|說的|指的).{0,16}是指[:：]?$`),
		regexp.MustCompile(`(?:请问|請問)?(?:你|您)(?:这次|這次|当前|當前|现在|現在|目前)?(?:是想|想|是打算|打算|是希望|希望|更倾向|更傾向|具体是在|具體是在|操作的是|用的是|使用的是|看的是|指的是|运行的是|跑的是).{1,50}(?:还是|還是)[^。；;？！?!]{1,50}[？?]`),
		regexp.MustCompile(`(?:请|請)(?:选择|選擇|挑选|挑選|指定|告知|告诉|告訴).{0,14}(?:哪[个個种種一]|方案|选项|選項|你的决定|你的決定|你的选择|你的選擇|是否|你是想|您是想)`),

		// English
		regexp.MustCompile(`(?i)\bplease\s+(?:confirm|approve|verify\s+and\s+confirm)\b`),
		regexp.MustCompile(`(?i)\bconfirm\b.{0,40}\b(?:if|whether|before|to\s+proceed|to\s+continue|this|the\s+plan|option|approach|which|go\s+ahead|apply|execute|start|below|above)\b`),
		regexp.MustCompile(`(?i)\b(?:awaiting|waiting\s+for)\s+(?:your\s+)?(?:confirmation|approval|reply|response|decision|go-ahead|sign-off|input)\b`),
		regexp.MustCompile(`(?i)\bbefore\s+i\s+(?:proceed|continue|start|edit|modify|apply|implement|execute|run|commit|push|deploy|delete|make\s+(?:any|these)\s+changes)\b`),
		regexp.MustCompile(`(?i)\b(?:once|after|when)\s+you\s+(?:confirm|approve|decide|choose)\b`),
		regexp.MustCompile(`(?i)\b(?:shall|should)\s+(?:i|we)\s+(?:proceed|continue|go\s+ahead|start|begin|implement|apply|execute|run|make\s+(?:any|these|the)\s+changes?|commit|push|deploy|publish|release|build|install|switch|fix|repair|update|edit|modify|change|refactor|clean(?:\s+up)?|remove|delete|drop|rename|sync|merge|rebase|revert|reset|create|add|write|format|test|go\s+with)\b`),
		regexp.MustCompile(`(?i)\b(?:would\s+you\s+like|do\s+you\s+want)\s+me\s+to\s+(?:proceed|continue|go\s+ahead|start|begin|implement|apply|execute|run|make\s+(?:any|these|the)\s+changes?|commit|push|deploy|publish|release|build|install|switch|fix|repair|update|edit|modify|change|refactor|clean(?:\s+up)?|remove|delete|drop|rename|sync|merge|rebase|revert|reset|create|add|write|format|test|do\s+(?:that|this|it))\b`),
		regexp.MustCompile(`(?i)\bwhat\s+would\s+you\s+like\s+me\s+to\s+do\s+with\b[^.?!]{1,60}\?`),
		regexp.MustCompile(`(?i)(?:^|[.,;:\s])want\s+me\s+to\s+(?:proceed|continue|go\s+ahead|start|begin|implement|apply|execute|run|make\s+(?:any|these|the)\s+changes?|commit|push|deploy|publish|release|build|install|switch|fix|repair|update|edit|modify|change|refactor|clean(?:\s+up)?|remove|delete|drop|rename|sync|merge|rebase|revert|reset|create|add|write|format|test|do\s+(?:that|this|it))\b[^.?!]{0,80}\?`),
		regexp.MustCompile(`(?i)\bdo\s+you\s+(?:approve\s+(?:this|the)|confirm|prefer\s+(?:option|approach))\b`),
		regexp.MustCompile(`(?i)\bwhich\s+(?:option|approach|plan|direction|one|strategy|path|version|route|branch)\s+(?:do\s+you\s+prefer|would\s+you\s+(?:like|prefer)|should\s+(?:i|we))\b`),
		regexp.MustCompile(`(?i)\bhow\s+(?:would\s+you\s+like|do\s+you\s+want|should\s+(?:i|we))\s+(?:to\s+)?(?:proceed|handle|approach|move\s+forward)\??\s*$`),
		regexp.MustCompile(`(?i)\bwould\s+you\s+(?:prefer|rather)\b[^.?!]{1,80}\?`),
		regexp.MustCompile(`(?i)\b(?:reply|respond)\s+(?:with\s+)?(?:["']?(?:yes|confirm|ok|proceed|approve|go|1|2|a|b)["']?|your\s+(?:choice|decision|preference))\b`),
		regexp.MustCompile(`(?i)\bgive\s+(?:me\s+)?the\s+go-ahead\b|\bready\s+for\s+(?:your\s+)?(?:confirmation|approval|go-ahead)\b|\bsay\s+the\s+word\s+and\s+i(?:'ll|\s+will)\b`),
		regexp.MustCompile(`(?i)\blet\s+me\s+know\s+(?:which\s+(?:option|approach|one)|whether\s+(?:to|i\s+should|you(?:'d|\s+would)\s+like\s+me\s+to)|if\s+i\s+should\s+(?:proceed|continue|go\s+ahead)|how\s+you(?:'d|\s+would)\s+like\s+to\s+proceed)\b`),

		// Japanese
		regexp.MustCompile(`ご確認(?:ください|いただけますか|をお願い|の上|後|待ち)|確認(?:してください|をお願いします|後|待ち)`),
		regexp.MustCompile(`(?:進め|続行し|実行し|適用し|変更し)て(?:も)?(?:よろしい|よい|いい)(?:でしょうか|ですか)`),
		regexp.MustCompile(`どちら(?:の案|の方法|にしますか|を選|がよい|がよろしい)|お選びください|ご指示ください|承認をお待ちして`),

		// Korean
		regexp.MustCompile(`확인해\s*주세요|확인\s*부탁드립니다|확인\s*후\s*(?:진행|수정|실행|적용)|확인\s*대기|승인해\s*주세요`),
		regexp.MustCompile(`(?:계속\s*)?(?:진행|적용|실행|수정)(?:할까요|해도\s*될까요)`),
		regexp.MustCompile(`어느\s*(?:방안|옵션|방법|안)|선택해\s*주세요`),

		// Spanish, French, German, Portuguese, Russian
		regexp.MustCompile(`(?i)(?:por\s+favor,?\s*confirma|confirma\s+(?:si|antes\s+de|qué\s+opción)|(?:puedo|debo)\s+(?:proceder|continuar|aplicar)|qué\s+opción\s+prefieres|esperando\s+tu\s+confirmación)`),
		regexp.MustCompile(`(?i)(?:veuillez\s+confirmer|merci\s+de\s+confirmer|confirmez(?:-moi)?\s+(?:si|avant\s+de|quelle\s+option)|puis-je\s+(?:procéder|continuer|appliquer)|quelle\s+option\s+préférez-vous|en\s+attente\s+de\s+votre\s+confirmation)`),
		regexp.MustCompile(`(?i)(?:bitte\s+bestätig|bestätige\s+(?:bitte|ob|vorher)|soll\s+ich\s+(?:fortfahren|weitermachen|das\s+umsetzen|die\s+änderungen)|welche\s+option\s+bevorzug|warte\s+auf\s+(?:deine|ihre)\s+bestätigung)`),
		regexp.MustCompile(`(?i)(?:por\s+favor,?\s*confirme|confirme\s+(?:se|antes\s+de|qual\s+opção)|posso\s+(?:prosseguir|continuar|aplicar)|qual\s+opção\s+(?:você\s+)?prefere|aguardando\s+(?:sua\s+)?confirmação)`),
		regexp.MustCompile(`(?i)(?:пожалуйста,?\s*подтвердите|подтвердите,?\s*(?:пожалуйста|что|перед|какой)|могу\s+ли\s+я\s+(?:продолжить|приступить|применить)|какой\s+вариант\s+(?:вы\s+)?предпочитаете|жду\s+вашего\s+подтверждения)`),
	}
)

var markdownListItemRe = regexp.MustCompile(`^\s*(?:>+\s*)*(?:(?:[-*•+]\s+(?:\[[ xX]\]\s+)?)|(?:\d+[.)、]\s+))`)

// DetectAwaitingReply inspects only the last 3 non-empty lines of the final
// assistant reply (ignoring thinking tags and fenced code blocks) and returns
// true when there is an explicit multilingual confirmation/decision prompt
// directed at the user.
func DetectAwaitingReply(text string) bool {
	lines := extractLastNonEmptyLines(text, awaitingReplyTailLines)
	if len(lines) == 0 {
		return false
	}
	optionQuestions := 0
	for _, rawLine := range lines {
		line := normalizeTailLine(rawLine)
		if line == "" {
			continue
		}
		for _, clause := range splitLineClauses(line) {
			if clauseNeedsReply(clause) {
				return true
			}
		}
		if markdownListItemRe.MatchString(rawLine) && endsWithQuestionMark(line) &&
			!matchesAnyPattern(line, awaitingReplyLogicNarrativePatterns) &&
			!matchesAnyPattern(line, awaitingReplyPoliteClausePatterns) {
			optionQuestions++
		}
	}
	return optionQuestions >= 2
}

func endsWithQuestionMark(line string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(line), " ）)】」』\"'”’")
	return strings.HasSuffix(trimmed, "？") || strings.HasSuffix(trimmed, "?")
}

func clauseNeedsReply(clause string) bool {
	if matchesAnyPattern(clause, awaitingReplyLogicNarrativePatterns) {
		return false
	}
	if idx := earliestPatternEnd(clause, awaitingReplyPastNarrativePatterns); idx >= 0 {
		rest, ok := clauseAfterNextComma(clause, idx)
		if !ok {
			return false
		}
		clause = rest
		if matchesAnyPattern(clause, awaitingReplyLogicNarrativePatterns) ||
			matchesAnyPattern(clause, awaitingReplyPastNarrativePatterns) {
			return false
		}
	}
	if idx := earliestPatternStart(clause, awaitingReplyPoliteClausePatterns); idx >= 0 {
		prefix, ok := prefixBeforeAppendedClause(clause, idx)
		if !ok {
			return false
		}
		clause = prefix
	}
	if awaitingReplyPoliteAnytimePattern.MatchString(clause) {
		return matchesAnyPattern(clause, awaitingReplyProposalExpectationPatterns)
	}
	return matchesAnyPattern(clause, awaitingReplyProposalExpectationPatterns) ||
		matchesAnyPattern(clause, awaitingReplyConfirmPatterns)
}

func splitLineClauses(line string) []string {
	runes := []rune(line)
	out := make([]string, 0, 4)
	start := 0
	flush := func(end int) {
		if end <= start {
			return
		}
		if trimmed := strings.TrimSpace(string(runes[start:end])); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == '。' || r == '！' || r == '!' || r == ';' || r == '；':
			flush(i)
			start = i + 1
		case r == '？':
			flush(i + 1)
			start = i + 1
		case r == '?':
			if i+1 == len(runes) || isSpaceRune(runes[i+1]) {
				flush(i + 1)
				start = i + 1
			}
		case r == '.':
			if i+1 < len(runes) && isSpaceRune(runes[i+1]) {
				flush(i)
				start = i + 1
			}
		}
	}
	flush(len(runes))
	return out
}

func isSpaceRune(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\u3000'
}

func earliestPatternStart(text string, patterns []*regexp.Regexp) int {
	earliest := -1
	for _, re := range patterns {
		if loc := re.FindStringIndex(text); loc != nil && (earliest < 0 || loc[0] < earliest) {
			earliest = loc[0]
		}
	}
	return earliest
}

func earliestPatternEnd(text string, patterns []*regexp.Regexp) int {
	earliestStart := -1
	earliestEnd := -1
	for _, re := range patterns {
		if loc := re.FindStringIndex(text); loc != nil && (earliestStart < 0 || loc[0] < earliestStart) {
			earliestStart = loc[0]
			earliestEnd = loc[1]
		}
	}
	return earliestEnd
}

func prefixBeforeAppendedClause(clause string, idx int) (string, bool) {
	if idx <= 0 {
		return "", false
	}
	rawPrefix := strings.TrimRight(clause[:idx], " \t")
	loc := trailingClauseSepRe.FindStringIndex(rawPrefix)
	if loc == nil {
		return "", false
	}
	prefix := strings.TrimSpace(rawPrefix[:loc[0]])
	if prefix == "" {
		return "", false
	}
	return prefix, true
}

func clauseAfterNextComma(clause string, afterIdx int) (string, bool) {
	if afterIdx < 0 || afterIdx >= len(clause) {
		return "", false
	}
	tail := clause[afterIdx:]
	sepIdx := strings.IndexAny(tail, "，,：:")
	if sepIdx < 0 {
		return "", false
	}
	_, size := utf8.DecodeRuneInString(tail[sepIdx:])
	rest := strings.TrimSpace(tail[sepIdx+size:])
	if rest == "" {
		return "", false
	}
	return rest, true
}

func extractLastNonEmptyLines(text string, limit int) []string {
	if limit <= 0 || strings.TrimSpace(text) == "" {
		return nil
	}
	cleaned := inlineThinkClosedRe.ReplaceAllString(text, "")
	cleaned = inlineThinkUnclosedRe.ReplaceAllString(cleaned, "")
	cleaned = strings.ReplaceAll(cleaned, "\r\n", "\n")
	cleaned = strings.ReplaceAll(cleaned, "\r", "\n")

	rawLines := strings.Split(cleaned, "\n")
	visible := make([]string, 0, len(rawLines))
	inFence := false
	var fenceChar byte
	fenceLen := 0

	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if char, n, ok := parseFencePrefix(trimmed); ok {
			if !inFence {
				inFence = true
				fenceChar = char
				fenceLen = n
				continue
			}
			if char == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				inFence = false
				fenceChar = 0
				fenceLen = 0
				continue
			}
		}
		if inFence {
			continue
		}
		if trimmed == "" || markdownRuleLineRe.MatchString(trimmed) {
			continue
		}
		visible = append(visible, trimmed)
	}

	if len(visible) <= limit {
		return visible
	}
	return visible[len(visible)-limit:]
}

func parseFencePrefix(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

func normalizeTailLine(line string) string {
	s := markdownBulletLeadRe.ReplaceAllString(line, "")
	s = markdownLinkRe.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "`", "")
	s = multiSpaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
	return s
}

func matchesAnyPattern(text string, patterns []*regexp.Regexp) bool {
	for _, re := range patterns {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

// extractFinalTurnAssistantText returns the final assistant text after the last
// tool call in the latest turn, or false when the turn errored or aborted.
func extractFinalTurnAssistantText(turns []MessageTurn) (string, bool) {
	if len(turns) == 0 {
		return "", false
	}
	start := len(turns)
	for start > 0 && turns[start-1].Info.Role != "user" {
		start--
	}
	finalText := ""
	hasAssistant := false
	for _, turn := range turns[start:] {
		if turn.Info.Role != "assistant" {
			continue
		}
		hasAssistant = true
		if turn.Info.Error != nil {
			return "", false
		}
		finish := strings.ToLower(strings.TrimSpace(turn.Info.Finish))
		if finish == "error" || finish == "aborted" {
			return "", false
		}
		for _, part := range turn.Parts {
			switch part.Type {
			case "text":
				if strings.TrimSpace(part.Text) != "" {
					finalText = part.Text
				}
			case "tool":
				finalText = ""
			}
		}
	}
	if !hasAssistant || strings.TrimSpace(finalText) == "" {
		return "", false
	}
	return finalText, true
}

func sessionTurnsNeedReply(turns []MessageTurn) bool {
	text, ok := extractFinalTurnAssistantText(turns)
	if !ok {
		return false
	}
	return DetectAwaitingReply(text)
}

func (s *Service) evaluateAwaitingReplyLockedState(sessionID string) (SessionInfo, bool) {
	meta, ok := s.store.Meta(sessionID)
	if !ok {
		return SessionInfo{}, false
	}
	next := false
	if !meta.Subagent && meta.ParentID == "" && meta.ArchivedAt == 0 {
		found := s.store.VisitTurns(sessionID, func(rec SessionRecord) {
			if !rec.Subagent && rec.ParentID == "" && rec.ArchivedAt == 0 {
				next = sessionTurnsNeedReply(rec.Turns)
			}
		})
		if !found {
			return SessionInfo{}, false
		}
	}
	updated, found, changed, err := s.store.SetAwaitingReply(sessionID, next)
	if err != nil || !found || !changed {
		return SessionInfo{}, false
	}
	return s.sessionInfo(updated), true
}

func (s *Service) clearAwaitingReplyState(sessionID string) (SessionInfo, bool) {
	updated, found, changed, err := s.store.SetAwaitingReply(sessionID, false)
	if err != nil || !found || !changed {
		return SessionInfo{}, false
	}
	return s.sessionInfo(updated), true
}

func (s *Service) syncAwaitingReplyAndBroadcast(sessionID string) {
	if info, changed := s.evaluateAwaitingReplyLockedState(sessionID); changed {
		s.broadcast(sessionID, SSEEvent{
			Type:       "session.updated",
			Properties: map[string]interface{}{"info": info},
		})
	}
}
